package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// ErrAlreadyListed says the lead is on the marketplace already; HTTP maps to 409.
var ErrAlreadyListed = errors.New("relist lead: already listed")

// RelistLeadCommand puts an unlisted lead back on the marketplace.
type RelistLeadCommand struct {
	LeadID platformlead.ID
	Reason string
}

// RelistLeadHandler relists a lead: ONE aggregate. It refuses a lead that is listed, and one whose number carries the
// do-not-contact mark (lifting the mark lists nothing, a person relists once it is lifted).
type RelistLeadHandler struct {
	uow      pg.UnitOfWork
	contacts unverifiedcontact.Repository
	mobiles  unverifiedcontact.MobileClaimer
	leads    platformlead.Repository
	now      func() time.Time
}

// NewRelistLeadHandler wires the handler.
func NewRelistLeadHandler(uow pg.UnitOfWork, contacts unverifiedcontact.Repository, mobiles unverifiedcontact.MobileClaimer, leads platformlead.Repository, now func() time.Time) RelistLeadHandler {
	if uow == nil || contacts == nil || mobiles == nil || leads == nil || now == nil {
		panic("command: NewRelistLeadHandler all dependencies required")
	}
	return RelistLeadHandler{uow: uow, contacts: contacts, mobiles: mobiles, leads: leads, now: now}
}

// Handle relists the lead.
func (h RelistLeadHandler) Handle(ctx context.Context, cmd RelistLeadCommand) error {
	if err := checkStaffReason(cmd.Reason); err != nil {
		return err
	}
	now := h.now()
	err := h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		if err := h.numberIsClear(ctx, cmd.LeadID); err != nil {
			return err
		}
		return h.leads.UpdateByID(ctx, cmd.LeadID, func(l *platformlead.PlatformLead) (bool, error) {
			if l.ListingState() == platformlead.Listed {
				return false, ErrAlreadyListed
			}
			if l.DoNotContactOn() {
				return false, fmt.Errorf("%w: cannot relist a lead whose number is marked", unverifiedcontact.ErrDoNotContact)
			}
			l.Relist(now)
			return true, nil
		})
	})
	if err != nil {
		if errors.Is(err, platformlead.ErrNotFound) || errors.Is(err, ErrAlreadyListed) || errors.Is(err, unverifiedcontact.ErrDoNotContact) {
			return err
		}
		return fmt.Errorf("relist lead: %w", err)
	}
	return nil
}

// numberIsClear locks the number of the lead's contact in the register and reads its mark as it stands now: a mark committed whose
// follower has not reached the lead yet still refuses, and one that arrives during this transaction waits for it (as publish does).
func (h RelistLeadHandler) numberIsClear(ctx context.Context, id platformlead.ID) error {
	l, err := h.leads.GetByID(ctx, id)
	if err != nil {
		return err
	}
	c, err := h.contacts.GetByID(ctx, l.SourceContactID())
	if err != nil {
		return fmt.Errorf("relist lead: load contact: %w", err)
	}
	// A refusal of the claim is the mark itself, which is read below; a live holder is the contact's own and is not this step's question.
	if _, _, err := h.mobiles.Claim(ctx, c.Form().MobileE164(), c.ID()); err != nil && !errors.Is(err, unverifiedcontact.ErrDoNotContact) {
		return fmt.Errorf("relist lead: lock number: %w", err)
	}
	c, err = h.contacts.GetByID(ctx, c.ID())
	if err != nil {
		return fmt.Errorf("relist lead: reload contact: %w", err)
	}
	if c.DoNotContact().On {
		return fmt.Errorf("%w: cannot relist a lead whose number is marked", unverifiedcontact.ErrDoNotContact)
	}
	return nil
}
