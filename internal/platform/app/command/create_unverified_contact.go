package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// CreateUnverifiedContactCommand is the Lead Agent "register a new raw
// contact" input.
type CreateUnverifiedContactCommand struct {
	Form      leadform.Form
	CreatedBy unverifiedcontact.MembershipID
}

// CreateUnverifiedContactResult holds the new contact's ID, and whether a contact with the same mobile number was
// rejected before (staff are warned, never refused).
type CreateUnverifiedContactResult struct {
	ContactID          unverifiedcontact.ID
	PreviouslyRejected bool
}

// CreateUnverifiedContactHandler creates a single contact aggregate.
// Add drains the CreatedEvent to the outbox in the same tx (ADR 0008).
// The mobile number is claimed in that transaction: a live contact or a lead already holding it refuses the create
// ([unverifiedcontact.ErrDuplicate]), and two creates of one number cannot both pass.
type CreateUnverifiedContactHandler struct {
	uow          pg.UnitOfWork
	contacts     unverifiedcontact.Repository
	mobiles      unverifiedcontact.MobileClaimer
	now          func() time.Time
	newContactID func() unverifiedcontact.ID
}

// NewCreateUnverifiedContactHandler wires the handler.
//
// newContactID is injected per TestArch_HandlersInjectIDFactory: random
// sources are hidden inputs that violate Pure Domain (TDL canon +
// Khorikov §8). Tests inject a deterministic counter for pinnable IDs.
func NewCreateUnverifiedContactHandler(
	uow pg.UnitOfWork,
	contacts unverifiedcontact.Repository,
	mobiles unverifiedcontact.MobileClaimer,
	now func() time.Time,
	newContactID func() unverifiedcontact.ID,
) CreateUnverifiedContactHandler {
	if newContactID == nil {
		panic("command: NewCreateUnverifiedContactHandler newContactID required")
	}
	if now == nil {
		panic("command: NewCreateUnverifiedContactHandler now required")
	}
	if mobiles == nil {
		panic("command: NewCreateUnverifiedContactHandler mobiles required")
	}
	return CreateUnverifiedContactHandler{uow: uow, contacts: contacts, mobiles: mobiles, now: now, newContactID: newContactID}
}

// Handle constructs + persists the new UnverifiedContact.
func (h CreateUnverifiedContactHandler) Handle(
	ctx context.Context,
	cmd CreateUnverifiedContactCommand,
) (CreateUnverifiedContactResult, error) {
	id := h.newContactID()
	c, err := unverifiedcontact.New(id, cmd.Form, cmd.CreatedBy, h.now())
	if err != nil {
		return CreateUnverifiedContactResult{}, fmt.Errorf("create unverified contact: %w", err)
	}
	var out CreateUnverifiedContactResult
	err = h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		holder, rejected, err := h.mobiles.Claim(ctx, cmd.Form.MobileE164(), "")
		if err != nil {
			return fmt.Errorf("claim mobile: %w", err)
		}
		if holder != nil {
			return &unverifiedcontact.DuplicateError{Holder: *holder}
		}
		if err := h.contacts.Add(ctx, c); err != nil {
			return fmt.Errorf("persist: %w", err)
		}
		out = CreateUnverifiedContactResult{ContactID: id, PreviouslyRejected: rejected}
		return nil
	})
	if err != nil {
		return CreateUnverifiedContactResult{}, fmt.Errorf("create unverified contact: %w", err)
	}
	return out, nil
}
