package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// EditUnverifiedContactCommand replaces the form of a contact still in the queue.
type EditUnverifiedContactCommand struct {
	ContactID unverifiedcontact.ID
	Form      leadform.Form
	EditedBy  unverifiedcontact.MembershipID
}

// EditUnverifiedContactHandler edits a contact in one transaction. A changed mobile number is claimed first: a live contact
// or a lead holding it refuses the edit ([unverifiedcontact.ErrDuplicate]), and two edits onto one number cannot both pass.
type EditUnverifiedContactHandler struct {
	uow      pg.UnitOfWork
	contacts unverifiedcontact.Repository
	mobiles  unverifiedcontact.MobileClaimer
	now      func() time.Time
}

// NewEditUnverifiedContactHandler wires the handler.
func NewEditUnverifiedContactHandler(
	uow pg.UnitOfWork,
	contacts unverifiedcontact.Repository,
	mobiles unverifiedcontact.MobileClaimer,
	now func() time.Time,
) EditUnverifiedContactHandler {
	if now == nil || mobiles == nil {
		panic("command: NewEditUnverifiedContactHandler now and mobiles required")
	}
	return EditUnverifiedContactHandler{uow: uow, contacts: contacts, mobiles: mobiles, now: now}
}

// Handle edits the contact.
func (h EditUnverifiedContactHandler) Handle(ctx context.Context, cmd EditUnverifiedContactCommand) error {
	now := h.now()
	err := h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		current, err := h.contacts.GetByID(ctx, cmd.ContactID)
		if err != nil {
			return err
		}
		if current.Form().MobileE164() != cmd.Form.MobileE164() && current.Editable() {
			holder, _, err := h.mobiles.Claim(ctx, cmd.Form.MobileE164(), cmd.ContactID)
			if err != nil {
				return fmt.Errorf("claim mobile: %w", err)
			}
			if holder != nil {
				return &unverifiedcontact.DuplicateError{Holder: *holder}
			}
		}
		return h.contacts.UpdateByID(ctx, cmd.ContactID, func(c *unverifiedcontact.UnverifiedContact) (bool, error) {
			_, err := c.Edit(cmd.Form, cmd.EditedBy, now)
			return err == nil, err
		})
	})
	if err != nil {
		if errors.Is(err, unverifiedcontact.ErrNotFound) {
			return ErrContactNotFound
		}
		return fmt.Errorf("edit unverified contact: %w", err)
	}
	return nil
}
