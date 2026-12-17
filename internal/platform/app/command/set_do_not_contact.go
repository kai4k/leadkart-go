package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// SetDoNotContactCommand turns a contact's do-not-contact mark on or off.
type SetDoNotContactCommand struct {
	ContactID unverifiedcontact.ID
	On        bool
	Reason    string
	By        unverifiedcontact.MembershipID
}

// SetDoNotContactHandler sets the mark. The event it records takes the contact's lead off the marketplace by the
// UnlistLeadOnDoNotContact subscriber (a second aggregate, a second transaction).
type SetDoNotContactHandler struct {
	contacts unverifiedcontact.Repository
	now      func() time.Time
}

// NewSetDoNotContactHandler wires the handler.
func NewSetDoNotContactHandler(contacts unverifiedcontact.Repository, now func() time.Time) SetDoNotContactHandler {
	if now == nil {
		panic("command: NewSetDoNotContactHandler now required")
	}
	return SetDoNotContactHandler{contacts: contacts, now: now}
}

// Handle sets or lifts the mark; setting the mark a contact already has is a no-op.
func (h SetDoNotContactHandler) Handle(ctx context.Context, cmd SetDoNotContactCommand) error {
	now := h.now()
	err := h.contacts.UpdateByID(ctx, cmd.ContactID, func(c *unverifiedcontact.UnverifiedContact) (bool, error) {
		if err := c.ChangeDoNotContact(cmd.On, cmd.Reason, cmd.By, now); err != nil {
			return false, err
		}
		return c.DoNotContact().On == cmd.On && c.DoNotContact().SetAt.Equal(now), nil
	})
	if err != nil {
		if errors.Is(err, unverifiedcontact.ErrNotFound) {
			return ErrContactNotFound
		}
		return fmt.Errorf("set do not contact: %w", err)
	}
	return nil
}
