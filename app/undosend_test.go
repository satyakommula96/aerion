package app

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/hkdb/aerion/internal/smtp"
)

type sendRecorder struct {
	mu     sync.Mutex
	sent   []string
	events []string
	drafts []string
	fail   bool
}

func newQueueTestApp(delay time.Duration, rec *sendRecorder) *App {
	a := &App{}
	a.sendQueue.delayFn = func() time.Duration { return delay }
	a.sendQueue.sendFn = func(_ string, msg smtp.ComposeMessage, _ string) error {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		if rec.fail {
			return errors.New("smtp down")
		}
		rec.sent = append(rec.sent, msg.Subject)
		return nil
	}
	a.sendQueue.saveDraftFn = func(_ string, msg smtp.ComposeMessage, _ string) (string, error) {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		rec.drafts = append(rec.drafts, msg.Subject)
		return "draft-1", nil
	}
	a.sendQueue.emitFn = func(event string, _ any) {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		rec.events = append(rec.events, event)
	}
	return a
}

func (r *sendRecorder) snapshot() (sent, events, drafts []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.sent...), append([]string(nil), r.events...), append([]string(nil), r.drafts...)
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestQueueSendSendsAfterDelay(t *testing.T) {
	rec := &sendRecorder{}
	a := newQueueTestApp(30*time.Millisecond, rec)
	id, err := a.QueueSend("acct", smtp.ComposeMessage{Subject: "hello"}, "")
	if err != nil || id == "" {
		t.Fatalf("QueueSend = %q, %v", id, err)
	}
	if sent, _, _ := rec.snapshot(); len(sent) != 0 {
		t.Fatal("sent before the delay elapsed")
	}
	waitFor(t, func() bool { s, _, _ := rec.snapshot(); return len(s) == 1 })
	_, events, _ := rec.snapshot()
	if len(events) != 1 || events[0] != "send:completed" {
		t.Fatalf("events = %v", events)
	}
}

func TestCancelQueuedSendReturnsMessageAndNeverSends(t *testing.T) {
	rec := &sendRecorder{}
	a := newQueueTestApp(50*time.Millisecond, rec)
	id, _ := a.QueueSend("acct", smtp.ComposeMessage{Subject: "oops"}, "d9")
	res, err := a.CancelQueuedSend(id)
	if err != nil || res.Message.Subject != "oops" || res.DraftID != "d9" || res.AccountID != "acct" {
		t.Fatalf("CancelQueuedSend = %+v, %v", res, err)
	}
	time.Sleep(100 * time.Millisecond)
	if sent, _, _ := rec.snapshot(); len(sent) != 0 {
		t.Fatal("cancelled message was sent")
	}
	if _, err := a.CancelQueuedSend(id); err == nil {
		t.Fatal("second cancel succeeded")
	}
}

func TestCancelAfterSendFails(t *testing.T) {
	rec := &sendRecorder{}
	a := newQueueTestApp(10*time.Millisecond, rec)
	id, _ := a.QueueSend("acct", smtp.ComposeMessage{Subject: "late"}, "")
	waitFor(t, func() bool { s, _, _ := rec.snapshot(); return len(s) == 1 })
	if _, err := a.CancelQueuedSend(id); err == nil {
		t.Fatal("cancel succeeded after the message was sent")
	}
}

// A failed queued send must not be lost: it's saved as a draft and handed back.
func TestQueuedSendFailureSavesDraft(t *testing.T) {
	rec := &sendRecorder{fail: true}
	a := newQueueTestApp(10*time.Millisecond, rec)
	if _, err := a.QueueSend("acct", smtp.ComposeMessage{Subject: "important"}, ""); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { _, e, _ := rec.snapshot(); return len(e) == 1 })
	_, events, drafts := rec.snapshot()
	if events[0] != "send:failed" || len(drafts) != 1 || drafts[0] != "important" {
		t.Fatalf("events=%v drafts=%v", events, drafts)
	}
}

// Quitting during the undo window sends the message instead of dropping it.
func TestFlushSendsPendingImmediately(t *testing.T) {
	rec := &sendRecorder{}
	a := newQueueTestApp(time.Hour, rec)
	for _, subj := range []string{"a", "b"} {
		if _, err := a.QueueSend("acct", smtp.ComposeMessage{Subject: subj}, ""); err != nil {
			t.Fatal(err)
		}
	}
	a.flushQueuedSends(2 * time.Second)
	if sent, _, _ := rec.snapshot(); len(sent) != 2 {
		t.Fatalf("flush sent %v, want both", sent)
	}
}

func TestQueueSendWithoutDelaySendsNow(t *testing.T) {
	rec := &sendRecorder{}
	a := newQueueTestApp(0, rec)
	id, err := a.QueueSend("acct", smtp.ComposeMessage{Subject: "now"}, "")
	if err != nil || id != "" {
		t.Fatalf("QueueSend = %q, %v", id, err)
	}
	if sent, _, _ := rec.snapshot(); len(sent) != 1 {
		t.Fatal("not sent immediately with delay off")
	}
}
