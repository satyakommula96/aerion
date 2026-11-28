package undo

import (
	"context"
	"fmt"

	imapPkg "github.com/hkdb/aerion/internal/imap"
)

// UndoContext provides dependencies for undo operations
type UndoContext interface {
	// GetIMAPConnectionForUndo returns an IMAP client for the account
	GetIMAPConnectionForUndo(ctx context.Context, accountID string) (*imapPkg.Client, func(), error)
	// UpdateLocalFlags updates flags in local database
	UpdateLocalFlags(messageIDs []string, isRead, isStarred *bool) error
	// MoveLocalMessages moves messages in local database
	MoveLocalMessages(messageIDs []string, folderID string) error
	// DeleteLocalMessages deletes messages from local database
	DeleteLocalMessages(messageIDs []string) error
	// FindLocalMessageIDs finds current local DB message IDs by RFC822 Message-ID and folder
	FindLocalMessageIDs(accountID, folderID string, rfc822MessageIDs []string) ([]string, error)
	// MoveMessagesToFolder moves messages using the full move pipeline (IMAP + local DB)
	MoveMessagesToFolder(messageIDs []string, destFolderID string) error
	// SetMessageFlag sets the read or starred flag through the full pipeline
	// (local DB, folder counts, UI events, IMAP)
	SetMessageFlag(messageIDs []string, flagType string, value bool) error
}

// FlagChangeCommand undoes an explicit read/unread or star/unstar action.
//
// It records each message's own state before the change, so undoing a
// "mark 5 as read" where 2 were already read leaves those 2 read. The
// restore goes through the normal flag pipeline (local DB, folder counts,
// UI events, IMAP) via UndoContext.SetMessageFlag.
//
// Only user-initiated actions create these. Automatic changes (the
// mark-as-read timer) never do: they flooded the stack and made undo
// reverse a background read flip instead of the user's action (#243).
type FlagChangeCommand struct {
	BaseCommand
	undoCtx  UndoContext
	flagType string          // FlagRead or FlagStarred
	previous map[string]bool // messageID -> flag value before the change
}

// Flag types for FlagChangeCommand.
const (
	FlagRead    = "read"
	FlagStarred = "starred"
)

// NewFlagChangeCommand creates a FlagChangeCommand. previous maps each
// affected message ID to its flag value before the change.
func NewFlagChangeCommand(undoCtx UndoContext, flagType string, previous map[string]bool, description string) *FlagChangeCommand {
	return &FlagChangeCommand{
		BaseCommand: NewBaseCommand(description),
		undoCtx:     undoCtx,
		flagType:    flagType,
		previous:    previous,
	}
}

// Execute performs the action (already done at creation time)
func (c *FlagChangeCommand) Execute() error { return nil }

// Undo restores every message's previous flag value.
func (c *FlagChangeCommand) Undo() error {
	var wasSet, wasClear []string
	for id, v := range c.previous {
		if v {
			wasSet = append(wasSet, id)
		} else {
			wasClear = append(wasClear, id)
		}
	}
	if len(wasSet) > 0 {
		if err := c.undoCtx.SetMessageFlag(wasSet, c.flagType, true); err != nil {
			return fmt.Errorf("failed to restore %s flag: %w", c.flagType, err)
		}
	}
	if len(wasClear) > 0 {
		if err := c.undoCtx.SetMessageFlag(wasClear, c.flagType, false); err != nil {
			return fmt.Errorf("failed to restore %s flag: %w", c.flagType, err)
		}
	}
	return nil
}

// MoveCommand handles moving messages between folders
type MoveCommand struct {
	BaseCommand
	undoCtx          UndoContext
	accountID        string
	rfc822MessageIDs []string // RFC822 Message-ID headers for reliable lookup
	sourceFolderID   string
	destFolderID     string
}

// NewMoveCommand creates a new MoveCommand
func NewMoveCommand(
	undoCtx UndoContext,
	accountID string,
	rfc822MessageIDs []string,
	sourceFolderID string,
	destFolderID string,
	description string,
) *MoveCommand {
	return &MoveCommand{
		BaseCommand:      NewBaseCommand(description),
		undoCtx:          undoCtx,
		accountID:        accountID,
		rfc822MessageIDs: rfc822MessageIDs,
		sourceFolderID:   sourceFolderID,
		destFolderID:     destFolderID,
	}
}

// Execute performs the action (already done at creation time)
func (c *MoveCommand) Execute() error { return nil }

// Undo reverses the move by finding current messages in the destination folder
// and moving them back using the standard move pipeline.
func (c *MoveCommand) Undo() error {
	// Find current local message IDs by RFC822 Message-ID in the destination folder
	localMsgIDs, err := c.undoCtx.FindLocalMessageIDs(c.accountID, c.destFolderID, c.rfc822MessageIDs)
	if err != nil {
		return fmt.Errorf("failed to find messages: %w", err)
	}
	if len(localMsgIDs) == 0 {
		return fmt.Errorf("messages not found in destination folder")
	}

	// Reuse the full move pipeline (IMAP + local DB + events)
	return c.undoCtx.MoveMessagesToFolder(localMsgIDs, c.sourceFolderID)
}
