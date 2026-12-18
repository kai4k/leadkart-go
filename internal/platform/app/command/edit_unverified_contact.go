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

// ErrWriteConflict means the edit's transaction met a concurrent one in a deadlock (pg 40P01: two edits swapping numbers take each
// other's number lock in turn) and the database rolled it back; nothing was changed. Wire shape: 409 write_conflict, retryable.
var ErrWriteConflict = errors.New("edit unverified contact: a concurrent change conflicted; retry")

// EditUnverifiedContactHandler edits a contact in one transaction. A changed mobile number is claimed inside the locked update: a live contact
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
		// The row is locked by the update; the mobile is compared and claimed on the contact as the lock sees it, so a
		// concurrent edit cannot change the number between the read and the claim.
		return h.contacts.UpdateByID(ctx, cmd.ContactID, func(c *unverifiedcontact.UnverifiedContact) (bool, error) {
			moved := c.Form().MobileE164() != cmd.Form.MobileE164()
			if _, err := c.Edit(cmd.Form, cmd.EditedBy, now); err != nil {
				return false, err
			}
			if moved {
				holder, _, err := h.mobiles.Claim(ctx, cmd.Form.MobileE164(), cmd.ContactID)
				if err != nil {
					return false, fmt.Errorf("claim mobile: %w", err)
				}
				if holder != nil {
					return false, &unverifiedcontact.DuplicateError{Holder: *holder}
				}
			}
			return true, nil
		})
	})
	if err != nil {
		if errors.Is(err, unverifiedcontact.ErrNotFound) {
			return ErrContactNotFound
		}
		if pg.IsDeadlock(err) {
			return fmt.Errorf("%w: %w", ErrWriteConflict, err)
		}
		return fmt.Errorf("edit unverified contact: %w", err)
	}
	return nil
}
