package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/domain/donotcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// SetDoNotContactCommand turns the do-not-contact mark of a contact's number on or off.
type SetDoNotContactCommand struct {
	ContactID unverifiedcontact.ID
	On        bool
	Reason    string
	By        unverifiedcontact.MembershipID
}

// errMobileMoved says the contact changed its number between the read that named it and the lock on it.
var errMobileMoved = errors.New("set do not contact: the contact moved to another number")

// maxSetAttempts bounds the retries of a mark that raced an edit of the contact's number.
const maxSetAttempts = 3

// SetDoNotContactHandler marks or lifts the mark of the number a contact holds. The mark belongs to the number, so the handler
// writes only the register (one aggregate, under the number's lock): every contact and lead of the number obeys it from then on,
// each reading it under the same lock. The event it records takes the number's leads off the marketplace through the
// FollowDoNotContact subscriber (a second aggregate, a second transaction, applied by version).
type SetDoNotContactHandler struct {
	uow      pg.UnitOfWork
	contacts unverifiedcontact.Repository
	numbers  donotcontact.Repository
	now      func() time.Time
}

// NewSetDoNotContactHandler wires the handler.
func NewSetDoNotContactHandler(uow pg.UnitOfWork, contacts unverifiedcontact.Repository, numbers donotcontact.Repository, now func() time.Time) SetDoNotContactHandler {
	if now == nil {
		panic("command: NewSetDoNotContactHandler now required")
	}
	return SetDoNotContactHandler{uow: uow, contacts: contacts, numbers: numbers, now: now}
}

// Handle sets or lifts the mark; setting the mark the number already has is a no-op. The contact is read to name its number, and
// read again once the number is locked: an edit that moved the contact in between makes the handler start over with its new
// number (the mark follows the number the contact holds when the lock is taken).
func (h SetDoNotContactHandler) Handle(ctx context.Context, cmd SetDoNotContactCommand) error {
	now := h.now()
	var err error
	for range maxSetAttempts {
		if err = h.attempt(ctx, cmd, now); !errors.Is(err, errMobileMoved) {
			break
		}
	}
	switch {
	case errors.Is(err, unverifiedcontact.ErrNotFound):
		return ErrContactNotFound
	case errors.Is(err, donotcontact.ErrInvalid):
		return fmt.Errorf("set do not contact: %w: %w", unverifiedcontact.ErrInvalid, err)
	case err != nil:
		return fmt.Errorf("set do not contact: %w", err)
	}
	return nil
}

// attempt is one try: the contact names the number, the number is locked, and the contact is read again under the lock.
func (h SetDoNotContactHandler) attempt(ctx context.Context, cmd SetDoNotContactCommand, now time.Time) error {
	return h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		c, err := h.contacts.GetByID(ctx, cmd.ContactID)
		if err != nil {
			return err
		}
		mobile := c.Form().MobileE164()
		return h.numbers.UpdateByID(ctx, donotcontact.ID(mobile), func(n *donotcontact.Number) (bool, error) {
			held, err := h.contacts.GetByID(ctx, cmd.ContactID)
			if err != nil {
				return false, err
			}
			if held.Form().MobileE164() != mobile {
				return false, errMobileMoved
			}
			return n.Change(cmd.On, cmd.Reason, cmd.By, cmd.ContactID, now)
		})
	})
}
