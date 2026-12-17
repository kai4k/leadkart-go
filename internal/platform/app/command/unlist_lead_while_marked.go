package command

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// UnlistReasonDoNotContact is the reason a lead carries when the do-not-contact mark takes it off the marketplace.
const UnlistReasonDoNotContact = "do_not_contact"

// UnlistLeadWhileMarkedCommand names the contact whose mark an event reported.
type UnlistLeadWhileMarkedCommand struct {
	ContactID unverifiedcontact.ID
}

// UnlistLeadWhileMarkedHandler takes a contact's lead off the marketplace when, and only when, the contact is marked do-not-contact
// now. The event that drives it can arrive late or twice, behind a lift and a relist by a person; what it reports is a past
// mark, so the handler reads the mark as it stands and acts on that, never on the event. A stale "on" therefore never unlists a
// lead whose mark was lifted. Reading the mark and unlisting are two transactions; a lift in between leaves the lead unlisted
// as the lift always does (it never lists a lead again by itself), and a person relists it.
type UnlistLeadWhileMarkedHandler struct {
	uow      pg.UnitOfWork
	contacts unverifiedcontact.Repository
	unlist   UnlistLeadHandler
}

// NewUnlistLeadWhileMarkedHandler wires the handler.
func NewUnlistLeadWhileMarkedHandler(uow pg.UnitOfWork, contacts unverifiedcontact.Repository, unlist UnlistLeadHandler) UnlistLeadWhileMarkedHandler {
	return UnlistLeadWhileMarkedHandler{uow: uow, contacts: contacts, unlist: unlist}
}

// Handle unlists the contact's lead while the contact's mark is on; with the mark off, or no lead yet, it does nothing.
func (h UnlistLeadWhileMarkedHandler) Handle(ctx context.Context, cmd UnlistLeadWhileMarkedCommand) error {
	var leadID string
	err := h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		c, err := h.contacts.GetByID(ctx, cmd.ContactID)
		if err != nil {
			return err
		}
		if c.DoNotContact().On {
			leadID = c.PlatformLeadID()
		}
		return nil
	})
	switch {
	case errors.Is(err, unverifiedcontact.ErrNotFound):
		return nil // a contact is never deleted: this is a foreign event, and there is nothing to act on
	case err != nil:
		return fmt.Errorf("unlist lead while marked: read the mark: %w", err)
	case leadID == "":
		return nil
	}
	return h.unlist.Handle(ctx, UnlistLeadCommand{LeadID: platformlead.ID(leadID), Reason: UnlistReasonDoNotContact})
}
