package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// RejectUnverifiedContactCommand is the staff "this contact is unusable" terminal-reject input: a reason from the closed set and
// the words staff typed.
type RejectUnverifiedContactCommand struct {
	ContactID  unverifiedcontact.ID
	ReasonCode unverifiedcontact.ReasonCode
	Reason     string
	RejectedBy unverifiedcontact.MembershipID
}

// RejectUnverifiedContactHandler runs the terminal-reject transition.
type RejectUnverifiedContactHandler struct {
	contacts unverifiedcontact.Repository
	now      func() time.Time
}

// NewRejectUnverifiedContactHandler wires the handler.
func NewRejectUnverifiedContactHandler(
	contacts unverifiedcontact.Repository,
	now func() time.Time,
) RejectUnverifiedContactHandler {
	if now == nil {
		panic("command: NewRejectUnverifiedContactHandler now required")
	}
	return RejectUnverifiedContactHandler{contacts: contacts, now: now}
}

// Handle drives the Reject transition; UpdateByID drains the
// RejectedEvent to the outbox in the same tx.
func (h RejectUnverifiedContactHandler) Handle(
	ctx context.Context,
	cmd RejectUnverifiedContactCommand,
) error {
	now := h.now()
	err := h.contacts.UpdateByID(ctx, cmd.ContactID, func(c *unverifiedcontact.UnverifiedContact) (bool, error) {
		// A reject needs no call: it fires from New when the form alone is clearly unusable, and a do-not-contact mark does not
		// block it (it contacts nobody).
		return true, c.MarkRejected(cmd.ReasonCode, cmd.Reason, cmd.RejectedBy, now)
	})
	if err != nil {
		if errors.Is(err, unverifiedcontact.ErrNotFound) {
			return ErrContactNotFound
		}
		return fmt.Errorf("reject unverified contact: %w", err)
	}
	return nil
}
