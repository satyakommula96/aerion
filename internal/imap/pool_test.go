package imap

import (
	"context"
	"errors"
	"testing"
	"time"
)

// newTestPoolWithDeadConn builds a pool holding one PooledConnection whose
// client is nil — the shape of a connection whose socket is already closed
// (isHealthyLocked returns false without touching the network).
func newTestPoolWithDeadConn(t *testing.T, lastUsed time.Time) (*Pool, *PooledConnection) {
	t.Helper()
	p := NewPool(DefaultPoolConfig(), nil)
	conn := &PooledConnection{accountID: "acct", createdAt: time.Now(), lastUsed: lastUsed}
	p.connections["acct"] = []*PooledConnection{conn}
	return p, conn
}

// A dead connection must leave the pool on Release. Before this, Release only
// withheld it from waiters and left it listed with a fresh lastUsed, so the
// fresh-window fast path in GetConnection kept handing it out (Proton Bridge).
func TestRelease_DiscardsUnhealthy(t *testing.T) {
	p, conn := newTestPoolWithDeadConn(t, time.Now())
	conn.inUse = true

	p.Release(conn)

	if conns := p.connections["acct"]; len(conns) != 0 {
		t.Fatalf("dead connection still in pool after Release: %d entries", len(conns))
	}
}

// The fresh window must never trust a connection without a live client.
func TestProbeIfStale_NeverTrustsNilClient(t *testing.T) {
	p, conn := newTestPoolWithDeadConn(t, time.Now())
	if p.probeIfStaleLocked(conn, "acct") {
		t.Fatal("probeIfStaleLocked trusted a fresh connection with a nil client")
	}
}

// Sanity on the window itself: short enough that a localhost bridge dropping
// idle connections cannot be trusted for long, long enough to cover a STATUS
// burst that reuses connections within milliseconds.
func TestHealthProbeFreshWindow(t *testing.T) {
	if healthProbeFreshWindow != 10*time.Second {
		t.Fatalf("healthProbeFreshWindow = %v, want 10s", healthProbeFreshWindow)
	}
	p, conn := newTestPoolWithDeadConn(t, time.Now().Add(-2*healthProbeFreshWindow))
	if p.probeIfStaleLocked(conn, "acct") {
		t.Fatal("stale nil-client connection reported healthy")
	}
}

// Reservation must count in-flight creations so concurrent acquisitions can't
// all pass the size check and overshoot MaxConnections (the burst that made
// Gmail slow-walk the last login by 25 s).
func TestReserveSlot_NeverExceedsMax(t *testing.T) {
	cfg := DefaultPoolConfig()
	cfg.MaxConnections = 3 // pin the cap: the arithmetic below assumes it, whatever the default is
	p := NewPool(cfg, nil)
	p.connections["a"] = []*PooledConnection{
		{accountID: "a", inUse: true},
		{accountID: "a", inUse: true},
	}

	p.mu.Lock()
	first := p.reserveSlotLocked("a")
	second := p.reserveSlotLocked("a")
	p.mu.Unlock()
	if !first {
		t.Fatal("first reservation should succeed (2 live + 0 pending < 3)")
	}
	if second {
		t.Fatal("second reservation should fail (2 live + 1 pending == 3)")
	}
	if p.pending["a"] != 1 {
		t.Fatalf("pending = %d, want 1", p.pending["a"])
	}

	p.unreserveSlot("a")
	if _, ok := p.pending["a"]; ok {
		t.Fatal("pending entry should be removed once it reaches zero")
	}
	p.mu.Lock()
	again := p.reserveSlotLocked("a")
	p.mu.Unlock()
	if !again {
		t.Fatal("reservation should succeed again after unreserve")
	}
}

// The chosen gate width — documents the trade-off (see createConcurrency).
func TestCreateConcurrency(t *testing.T) {
	if createConcurrency != 2 {
		t.Fatalf("createConcurrency = %d, want 2", createConcurrency)
	}
}

// At most createConcurrency logins in flight per account: the next creator
// for the same account waits for the gate; another account is not held up.
func TestCreateGate_BoundsPerAccount(t *testing.T) {
	p := NewPool(DefaultPoolConfig(), nil)

	p.mu.Lock()
	gateA := p.gateForLocked("a")
	gateB := p.gateForLocked("b")
	p.mu.Unlock()

	for i := 0; i < createConcurrency; i++ {
		gateA <- struct{}{} // createConcurrency creators for "a" hold the gate
	}

	entered := make(chan struct{})
	go func() {
		gateA <- struct{}{} // one more creator for "a" must block here
		close(entered)
	}()

	select {
	case <-entered:
		t.Fatal("extra creator for the same account entered while the gate was full")
	case <-time.After(100 * time.Millisecond):
	}

	select {
	case gateB <- struct{}{}: // a different account is independent
		<-gateB
	default:
		t.Fatal("gate for another account should be free")
	}

	<-gateA // one creator finishes
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("waiting creator did not proceed after a gate slot was released")
	}
}

// A dead idle connection must be evicted on acquisition, freeing its slot for
// a fresh login. Before, the probe failure just skipped it: with the pool full
// of dead connections every caller waited out WaiterTimeout (2 min) until
// CleanupIdle removed them 15 minutes later.
func TestGetConnection_EvictsDeadIdleConnection(t *testing.T) {
	cfg := DefaultPoolConfig()
	cfg.MaxConnections = 1
	cfg.WaiterTimeout = 5 * time.Second
	credsCalled := false
	p := NewPool(cfg, func(string) (*ClientConfig, error) {
		credsCalled = true
		return nil, errors.New("no credentials in test")
	})
	dead := &PooledConnection{accountID: "acct", lastUsed: time.Now().Add(-time.Hour)}
	p.connections["acct"] = []*PooledConnection{dead}

	start := time.Now()
	_, err := p.GetConnection(context.Background(), "acct")
	if err == nil {
		t.Fatal("expected the credential error from creating a replacement")
	}
	if !credsCalled {
		t.Fatalf("GetConnection waited instead of replacing the dead connection: %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("acquisition took %v; dead connection should be evicted immediately", d)
	}
	if n := len(p.connections["acct"]); n != 0 {
		t.Fatalf("dead connection still in pool: %d entries", n)
	}
}

// Discarding a connection frees a slot, so a queued waiter must be woken to
// open a replacement instead of sitting out WaiterTimeout.
func TestDiscard_WakesWaiter(t *testing.T) {
	p, conn := newTestPoolWithDeadConn(t, time.Now())
	waiter := make(chan *PooledConnection, 1)
	p.waiters["acct"] = []chan *PooledConnection{waiter}

	p.Discard(conn)

	select {
	case got := <-waiter:
		if got != poolRetrySignal {
			t.Fatalf("waiter got %p, want poolRetrySignal", got)
		}
	default:
		t.Fatal("waiter was not woken after Discard freed a slot")
	}
	if n := len(p.waiters["acct"]); n != 0 {
		t.Fatalf("woken waiter still queued: %d", n)
	}
}

// A waiter that gives up after Release already dequeued it and sent a
// connection must hand that connection back; otherwise it stays inUse forever
// and permanently costs the account a pool slot.
func TestAbandonWaiter_RecoversHandedOffConnection(t *testing.T) {
	p, conn := newTestPoolWithDeadConn(t, time.Now())
	conn.inUse = true
	waiter := make(chan *PooledConnection, 1)
	waiter <- conn // Release dequeued the waiter and sent before it timed out

	p.abandonWaiter("acct", waiter)

	// conn has no client, so the recovering Release discards it — either way
	// it must no longer be held.
	if n := len(p.connections["acct"]); n != 0 {
		t.Fatalf("handed-off connection stranded in pool: %d entries", n)
	}
}
