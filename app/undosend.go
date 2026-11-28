package app

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hkdb/aerion/internal/logging"
	"github.com/hkdb/aerion/internal/smtp"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// ============================================================================
// Undo send
//
// With an undo-send delay configured, the composer queues a message here
// instead of sending it. It goes out when the delay elapses, unless the user
// cancels it first (CancelQueuedSend), which hands the message back so the
// composer can reopen it.
//
// Nothing is lost: if a queued send fails, the message is saved as a draft
// and handed back for the composer to reopen; if the app shuts down while
// sends are pending, they are sent immediately (Shutdown → flushQueuedSends).
// ============================================================================

type queuedSend struct {
	accountID string
	message   smtp.ComposeMessage
	draftID   string
	timer     *time.Timer
}

// QueuedSendResult is a cancelled or failed queued send, handed back for
// the composer to reopen.
type QueuedSendResult struct {
	ID        string              `json:"id"`
	AccountID string              `json:"accountId"`
	DraftID   string              `json:"draftId"`
	Message   smtp.ComposeMessage `json:"message"`
	Error     string              `json:"error,omitempty"`
}

type sendQueue struct {
	mu       sync.Mutex
	pending  map[string]*queuedSend
	inFlight sync.WaitGroup
	nextID   atomic.Uint64

	// Test seams; nil means the real implementation.
	delayFn     func() time.Duration
	sendFn      func(accountID string, msg smtp.ComposeMessage, draftID string) error
	saveDraftFn func(accountID string, msg smtp.ComposeMessage, draftID string) (string, error)
	emitFn      func(event string, data any)
}

func (q *sendQueue) init() {
	q.mu.Lock()
	if q.pending == nil {
		q.pending = map[string]*queuedSend{}
	}
	q.mu.Unlock()
}

// GetUndoSendSeconds returns the undo-send delay in seconds (0 = off).
func (a *App) GetUndoSendSeconds() (int, error) {
	return a.settingsStore.GetUndoSendSeconds()
}

// SetUndoSendSeconds sets the undo-send delay in seconds (0 = off).
func (a *App) SetUndoSendSeconds(seconds int) error {
	return a.settingsStore.SetUndoSendSeconds(seconds)
}

// QueueSend sends msg after the undo-send delay and returns an ID for
// CancelQueuedSend. draftID, if set, is the composer's draft, deleted once
// the message has actually been sent. With the delay off it sends at once
// and returns "".
func (a *App) QueueSend(accountID string, msg smtp.ComposeMessage, draftID string) (string, error) {
	q := &a.sendQueue
	delay := a.undoSendDelay()
	if delay <= 0 {
		if err := a.sendQueuedNow(accountID, msg, draftID); err != nil {
			return "", err
		}
		return "", nil
	}

	q.init()
	id := strconv.FormatUint(q.nextID.Add(1), 10)
	qs := &queuedSend{accountID: accountID, message: msg, draftID: draftID}

	q.mu.Lock()
	q.pending[id] = qs
	// Registered under the lock so a concurrent flush always sees this send
	// either as pending or as in flight.
	qs.timer = time.AfterFunc(delay, func() { a.fireQueuedSend(id) })
	q.mu.Unlock()

	log := logging.WithComponent("app.undosend")
	log.Info().Str("id", id).Dur("delay", delay).Msg("Queued message for sending")
	return id, nil
}

// CancelQueuedSend stops a queued send before it goes out and returns the
// message so it can be reopened in the composer. It fails if the message is
// already being sent (or was sent).
func (a *App) CancelQueuedSend(id string) (*QueuedSendResult, error) {
	q := &a.sendQueue
	q.init()
	q.mu.Lock()
	defer q.mu.Unlock()

	qs, ok := q.pending[id]
	if !ok || !qs.timer.Stop() {
		return nil, fmt.Errorf("message has already been sent")
	}
	delete(q.pending, id)
	log := logging.WithComponent("app.undosend")
	log.Info().Str("id", id).Msg("Queued send cancelled")
	return &QueuedSendResult{ID: id, AccountID: qs.accountID, DraftID: qs.draftID, Message: qs.message}, nil
}

// fireQueuedSend runs when a queued send's delay elapses.
func (a *App) fireQueuedSend(id string) {
	q := &a.sendQueue
	q.mu.Lock()
	qs, ok := q.pending[id]
	if !ok {
		q.mu.Unlock()
		return // cancelled or flushed
	}
	delete(q.pending, id)
	q.inFlight.Add(1)
	q.mu.Unlock()
	defer q.inFlight.Done()
	defer recoverPanic("app.undosend", "send queued message")

	a.deliverQueued(id, qs)
}

// deliverQueued sends a dequeued message and reports the outcome to the UI.
func (a *App) deliverQueued(id string, qs *queuedSend) {
	log := logging.WithComponent("app.undosend")
	err := a.sendQueuedNow(qs.accountID, qs.message, qs.draftID)
	if err == nil {
		a.emitSendEvent("send:completed", map[string]any{"id": id})
		return
	}

	// Don't lose the message: keep it as a draft and hand it back.
	log.Error().Err(err).Str("id", id).Msg("Queued send failed; saving as draft")
	draftID := qs.draftID
	if saved, saveErr := a.saveQueuedAsDraft(qs.accountID, qs.message, qs.draftID); saveErr == nil {
		draftID = saved
	} else {
		log.Error().Err(saveErr).Str("id", id).Msg("Failed to save failed queued send as draft")
	}
	a.emitSendEvent("send:failed", QueuedSendResult{
		ID: id, AccountID: qs.accountID, DraftID: draftID, Message: qs.message, Error: err.Error(),
	})
}

// sendQueuedNow sends a message exactly as SendMessage does, then deletes
// the composer's draft.
func (a *App) sendQueuedNow(accountID string, msg smtp.ComposeMessage, draftID string) error {
	if f := a.sendQueue.sendFn; f != nil {
		return f(accountID, msg, draftID)
	}
	if err := a.SendMessage(accountID, msg); err != nil {
		return err
	}
	if draftID != "" {
		if err := a.DeleteDraft(draftID); err != nil {
			log := logging.WithComponent("app.undosend")
			log.Warn().Err(err).Str("draftID", draftID).Msg("Failed to delete draft after send")
		}
	}
	return nil
}

// flushQueuedSends sends every pending message immediately and waits (up to
// timeout) for sends already in progress. Called on shutdown so quitting
// during the undo window never drops a message.
func (a *App) flushQueuedSends(timeout time.Duration) {
	q := &a.sendQueue
	q.init()
	q.mu.Lock()
	var toSend []string
	for id, qs := range q.pending {
		if qs.timer.Stop() {
			toSend = append(toSend, id)
		}
	}
	q.mu.Unlock()

	log := logging.WithComponent("app.undosend")
	if len(toSend) > 0 {
		log.Info().Int("count", len(toSend)).Msg("Sending queued messages before shutdown")
	}
	for _, id := range toSend {
		a.fireQueuedSend(id)
	}

	done := make(chan struct{})
	go func() { q.inFlight.Wait(); close(done) }()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	select {
	case <-done:
	case <-ctx.Done():
		log.Warn().Msg("Timed out waiting for queued sends to finish")
	}
}

func (a *App) undoSendDelay() time.Duration {
	if f := a.sendQueue.delayFn; f != nil {
		return f()
	}
	seconds, _ := a.settingsStore.GetUndoSendSeconds()
	return time.Duration(seconds) * time.Second
}

func (a *App) saveQueuedAsDraft(accountID string, msg smtp.ComposeMessage, draftID string) (string, error) {
	if f := a.sendQueue.saveDraftFn; f != nil {
		return f(accountID, msg, draftID)
	}
	res, err := a.SaveDraft(accountID, msg, draftID)
	if err != nil {
		return "", err
	}
	if res == nil || res.Draft == nil {
		return draftID, nil
	}
	return res.Draft.ID, nil
}

func (a *App) emitSendEvent(event string, data any) {
	if f := a.sendQueue.emitFn; f != nil {
		f(event, data)
		return
	}
	wailsRuntime.EventsEmit(a.ctx, event, data)
}
