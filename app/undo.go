package app

import (
	"context"
	"fmt"

	"github.com/hkdb/aerion/internal/imap"
	"github.com/hkdb/aerion/internal/undo"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// ============================================================================
// Undo API - Exposed to frontend via Wails bindings
// ============================================================================

// Undo reverses the most recent undoable move (archive, trash, spam, move to
// folder) and returns its description.
//
// Read/star changes are skipped here: they are undone only through their own
// toast (UndoByID). The move toasts call Undo(), so letting it pop a later
// flag change would make "Undo" on an archive toast reverse an unrelated
// star instead (#243).
func (a *App) Undo() (string, error) {
	cmd := a.undoStack.PopLatest(func(c undo.Command) bool {
		_, isFlag := c.(*undo.FlagChangeCommand)
		return !isFlag
	})
	return a.runUndo(cmd)
}

// UndoByID reverses one specific action, identified by the ID returned when
// it was performed (e.g. from SetReadWithUndo), and returns its description.
func (a *App) UndoByID(id string) (string, error) {
	return a.runUndo(a.undoStack.PopByID(id))
}

// runUndo executes cmd's undo. A failed undo goes back on the stack so the
// user can retry it, instead of being lost.
func (a *App) runUndo(cmd undo.Command) (string, error) {
	if cmd == nil {
		return "", fmt.Errorf("nothing to undo")
	}

	if err := cmd.Undo(); err != nil {
		a.undoStack.Restore(cmd)
		return "", fmt.Errorf("undo failed: %w", err)
	}

	// Emit event to refresh UI
	wailsRuntime.EventsEmit(a.ctx, "undo:completed", cmd.Description())

	return cmd.Description(), nil
}

// SetReadWithUndo marks messages read (isRead) or unread for an explicit
// user action and records an undo entry. It returns the entry's ID for the
// toast's Undo button (UndoByID). Automatic marking (the mark-as-read timer)
// must keep using MarkAsRead, which records nothing.
func (a *App) SetReadWithUndo(messageIDs []string, isRead bool) (string, error) {
	return a.setFlagWithUndo(messageIDs, undo.FlagRead, isRead)
}

// SetStarredWithUndo stars or unstars messages for an explicit user action
// and records an undo entry, returning its ID (see SetReadWithUndo).
func (a *App) SetStarredWithUndo(messageIDs []string, isStarred bool) (string, error) {
	return a.setFlagWithUndo(messageIDs, undo.FlagStarred, isStarred)
}

func (a *App) setFlagWithUndo(messageIDs []string, flagType string, value bool) (string, error) {
	if len(messageIDs) == 0 {
		return "", nil
	}
	// Read changes cover same-folder duplicate copies (setReadStatus expands
	// them too); capture their prior state as well.
	if flagType == undo.FlagRead {
		messageIDs = a.expandToFolderCopies(messageIDs)
	}
	messages, err := a.messageStore.GetByIDs(messageIDs)
	if err != nil {
		return "", fmt.Errorf("failed to get messages: %w", err)
	}

	previous := make(map[string]bool, len(messages))
	changed := false
	for _, m := range messages {
		was := m.IsStarred
		if flagType == undo.FlagRead {
			was = m.IsRead
		}
		previous[m.ID] = was
		if was != value {
			changed = true
		}
	}

	if err := a.SetMessageFlag(messageIDs, flagType, value); err != nil {
		return "", err
	}
	if !changed {
		return "", nil // nothing actually changed; nothing to undo
	}

	cmd := undo.NewFlagChangeCommand(a, flagType, previous, flagUndoDescription(flagType, value, len(previous)))
	a.undoStack.Push(cmd)
	return cmd.ID(), nil
}

func flagUndoDescription(flagType string, value bool, n int) string {
	var action string
	switch {
	case flagType == undo.FlagRead && value:
		action = "Mark as read"
	case flagType == undo.FlagRead:
		action = "Mark as unread"
	case value:
		action = "Star"
	default:
		action = "Unstar"
	}
	if n == 1 {
		return action
	}
	return fmt.Sprintf("%s (%d messages)", action, n)
}

// SetMessageFlag implements undo.UndoContext: it sets the read or starred
// flag through the normal pipeline (local DB, folder counts, events, IMAP).
func (a *App) SetMessageFlag(messageIDs []string, flagType string, value bool) error {
	switch flagType {
	case undo.FlagRead:
		return a.setReadStatus(messageIDs, value)
	case undo.FlagStarred:
		return a.setStarredStatus(messageIDs, value)
	default:
		return fmt.Errorf("unknown flag type: %s", flagType)
	}
}

// CanUndo returns true if there's an action that can be undone
func (a *App) CanUndo() bool {
	return a.undoStack.CanUndo()
}

// GetUndoDescription returns the description of what would be undone
func (a *App) GetUndoDescription() string {
	cmd := a.undoStack.Peek()
	if cmd == nil {
		return ""
	}
	return cmd.Description()
}

// ============================================================================
// UndoContext Implementation - Required for undo.Command operations
// ============================================================================

// GetIMAPConnectionForUndo implements undo.UndoContext
func (a *App) GetIMAPConnectionForUndo(ctx context.Context, accountID string) (*imap.Client, func(), error) {
	poolConn, err := a.imapPool.GetConnection(ctx, accountID)
	if err != nil {
		return nil, nil, err
	}
	return poolConn.Client(), func() { a.imapPool.Release(poolConn) }, nil
}

// UpdateLocalFlags implements undo.UndoContext
func (a *App) UpdateLocalFlags(messageIDs []string, isRead, isStarred *bool) error {
	err := a.messageStore.UpdateFlagsBatch(messageIDs, isRead, isStarred)
	if err != nil {
		return err
	}
	// Emit a per-flag event so each listener sees the typed payload it
	// expects. UpdateLocalFlags is called by undo commands; today each
	// command flips exactly one flag (either read or starred), so in
	// practice only one branch fires. The if/if (not if/else) shape
	// covers a hypothetical future undo that combines both without
	// changing this call site.
	if isRead != nil {
		wailsRuntime.EventsEmit(a.ctx, "messages:readChanged", map[string]interface{}{
			"messageIds": messageIDs,
			"isRead":     *isRead,
		})
	}
	if isStarred != nil {
		wailsRuntime.EventsEmit(a.ctx, "messages:starredChanged", map[string]interface{}{
			"messageIds": messageIDs,
			"isStarred":  *isStarred,
		})
	}
	return nil
}

// MoveLocalMessages implements undo.UndoContext
func (a *App) MoveLocalMessages(messageIDs []string, folderID string) error {
	// Get the source folder IDs before moving (for count updates)
	messages, err := a.messageStore.GetByIDs(messageIDs)
	if err != nil {
		return fmt.Errorf("failed to get messages: %w", err)
	}

	// Per-source-folder deltas from the pre-move message objects
	srcTotal := make(map[string]int)
	srcUnread := make(map[string]int)
	for _, msg := range messages {
		srcTotal[msg.FolderID]++
		if !msg.IsRead {
			srcUnread[msg.FolderID]++
		}
	}

	// Move messages in database
	err = a.messageStore.MoveMessages(messageIDs, folderID)
	if err != nil {
		return err
	}

	// Emit messages:moved event
	wailsRuntime.EventsEmit(a.ctx, "messages:moved", map[string]interface{}{
		"messageIds":   messageIDs,
		"destFolderId": folderID,
	})

	// Update folder counts for all affected folders (source + destination).
	// Deltas, not a recount — see folder_counts.go.
	go func() {
		defer recoverPanic("app.undo", "update folder counts")
		folderCounts := make(map[string]int)
		for sourceFolderID, n := range srcTotal {
			a.adjustFolderCounts(folderCounts, sourceFolderID, -n, -srcUnread[sourceFolderID])
		}
		a.adjustFolderCounts(folderCounts, folderID, len(messages), unreadIn(messages))
		a.emitFolderCounts(folderCounts)
	}()

	return nil
}

// DeleteLocalMessages implements undo.UndoContext
func (a *App) DeleteLocalMessages(messageIDs []string) error {
	err := a.messageStore.DeleteBatch(messageIDs)
	if err == nil {
		wailsRuntime.EventsEmit(a.ctx, "messages:deleted", messageIDs)
	}
	return err
}

// FindLocalMessageIDs implements undo.UndoContext
// Finds current local DB message IDs by RFC822 Message-ID header and folder
func (a *App) FindLocalMessageIDs(accountID, folderID string, rfc822MessageIDs []string) ([]string, error) {
	return a.messageStore.GetIDsByMessageIDs(accountID, folderID, rfc822MessageIDs)
}

// MoveMessagesToFolder implements undo.UndoContext
// Delegates to the standard MoveToFolder pipeline (IMAP + local DB + events)
func (a *App) MoveMessagesToFolder(messageIDs []string, destFolderID string) error {
	return a.MoveToFolder(messageIDs, destFolderID)
}
