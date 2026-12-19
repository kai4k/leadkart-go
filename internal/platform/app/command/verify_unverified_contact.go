package command

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/verificationcall"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

// ErrContactAlreadyTerminal signals the contact is already Verified or
// Rejected. The handler refuses rather than publish a second lead; HTTP maps to 409.
var ErrContactAlreadyTerminal = errors.New("verify: contact already in terminal state")

// MaxPublicNote bounds the note a company sees beside a lead.
const MaxPublicNote = 500

// VerifyUnverifiedContactCommand is staff's "publish this contact as a marketplace lead" input: the tier, optionally their own
// sale limit and price, whether the GST number was checked, the contact's answer to the one consent question and a note the
// companies see.
type VerifyUnverifiedContactCommand struct {
	ContactID          unverifiedcontact.ID
	VerifiedBy         unverifiedcontact.MembershipID
	Tier               platformlead.Tier
	SaleLimit          *int
	PriceOverridePaisa *int64
	GstVerified        bool
	ConsentGiven       bool
	PublicNote         string
}

// VerifyUnverifiedContactResult holds the id the lead will have once published.
type VerifyUnverifiedContactResult struct {
	PlatformLeadID platformlead.ID
}

// VerifyUnverifiedContactHandler verifies a contact: ONE aggregate, the contact (design call 27). It marks the contact verified,
// mints the lead's id and stores it on the contact, and enqueues platform.contact_verified.v1 in the same transaction. The lead
// itself is written by [PublishLeadHandler], driven by that event, so a verify never holds two aggregates.
type VerifyUnverifiedContactHandler struct {
	uow       pg.UnitOfWork
	contacts  unverifiedcontact.Repository
	tiers     TierReader
	outboxEnq OutboxEnqueuer
	now       func() time.Time
	newLeadID func() platformlead.ID
	calls     verificationcall.Repository
}

// NewVerifyUnverifiedContactHandler wires the handler.
//
// newLeadID is injected per TestArch_HandlersInjectIDFactory; tests inject a deterministic counter for pinnable IDs.
func NewVerifyUnverifiedContactHandler(
	uow pg.UnitOfWork,
	contacts unverifiedcontact.Repository,
	calls verificationcall.Repository,
	tiers TierReader,
	outboxEnq OutboxEnqueuer,
	now func() time.Time,
	newLeadID func() platformlead.ID,
) VerifyUnverifiedContactHandler {
	if calls == nil {
		panic("command: NewVerifyUnverifiedContactHandler calls repository required")
	}
	if tiers == nil {
		panic("command: NewVerifyUnverifiedContactHandler tiers reader required")
	}
	if newLeadID == nil {
		panic("command: NewVerifyUnverifiedContactHandler newLeadID required")
	}
	if now == nil {
		panic("command: NewVerifyUnverifiedContactHandler now required")
	}
	return VerifyUnverifiedContactHandler{uow: uow, contacts: contacts, calls: calls, tiers: tiers, outboxEnq: outboxEnq, now: now, newLeadID: newLeadID}
}

// declinedOnCall reports whether the latest call that asked the consent question was answered No. Both verifies read it under the
// contact's lock, so a call logged first is honoured.
func declinedOnCall(ctx context.Context, calls verificationcall.Repository, id unverifiedcontact.ID) (bool, error) {
	list, err := calls.ListByContact(ctx, id) // newest first
	if err != nil {
		return false, fmt.Errorf("list calls: %w", err)
	}
	for _, c := range list {
		if a := c.ConsentGiven(); a != nil {
			return !*a, nil
		}
	}
	return false, nil
}

// checkVerifyInput refuses what staff typed, naming the field: the consent a verify needs, the tier, the bounds and the note.
func checkVerifyInput(cmd VerifyUnverifiedContactCommand) error {
	if cmd.VerifiedBy.IsZero() {
		return errors.New("verify: verifiedBy required")
	}
	if !cmd.ConsentGiven {
		return fieldcheck.Invalid(platformlead.ErrInvalid, "consent_given", "consent_required", "a verified lead needs the contact's consent to share its details")
	}
	if err := platformlead.CheckPublishInput(cmd.Tier, cmd.SaleLimit, cmd.PriceOverridePaisa); err != nil {
		return err
	}
	if len(strings.TrimSpace(cmd.PublicNote)) > MaxPublicNote {
		return fieldcheck.Invalid(platformlead.ErrInvalid, "public_note", "too_long", "public_note must be at most %d characters", MaxPublicNote)
	}
	return nil
}

// Handle verifies the contact and enqueues the event that publishes its lead.
func (h VerifyUnverifiedContactHandler) Handle(ctx context.Context, cmd VerifyUnverifiedContactCommand) (VerifyUnverifiedContactResult, error) {
	if err := checkVerifyInput(cmd); err != nil {
		return VerifyUnverifiedContactResult{}, err
	}
	cfg, err := h.tiers.GetTier(ctx, cmd.Tier)
	if err != nil {
		return VerifyUnverifiedContactResult{}, fmt.Errorf("resolve tier: %w", err)
	}
	saleLimit := cfg.DefaultSaleLimit
	if cmd.SaleLimit != nil {
		saleLimit = *cmd.SaleLimit
	}
	leadID := h.newLeadID()
	now := h.now()

	err = h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		var dncVersion int64
		err := h.contacts.UpdateByID(ctx, cmd.ContactID, func(c *unverifiedcontact.UnverifiedContact) (bool, error) {
			// Decided under the contact's lock: a terminal contact is refused, never verified twice.
			switch c.State() {
			case unverifiedcontact.StateVerified, unverifiedcontact.StateRejected:
				return false, ErrContactAlreadyTerminal
			case unverifiedcontact.StateNew, unverifiedcontact.StateInCall, unverifiedcontact.StateBusy:
			}
			if declined, err := declinedOnCall(ctx, h.calls, cmd.ContactID); err != nil {
				return false, err
			} else if declined {
				return false, fieldcheck.Invalid(platformlead.ErrInvalid, "consent_given", "consent_declined", "the contact's last call recorded that they did not consent")
			}
			// Verify requires InCall; promote from New if the caller skipped the call-log step.
			if c.State() != unverifiedcontact.StateInCall {
				if err := c.StartCall(now); err != nil {
					return false, err
				}
			}
			dncVersion = c.DoNotContact().Version
			return true, c.MarkVerified(leadID.String(), cmd.VerifiedBy, now)
		})
		if err != nil {
			if errors.Is(err, unverifiedcontact.ErrNotFound) {
				return ErrContactNotFound
			}
			return fmt.Errorf("verify contact: %w", err)
		}
		ev := integrationevents.ContactVerifiedV1{
			ContactID: cmd.ContactID.String(), PlatformLeadID: leadID.String(), Tier: cmd.Tier.String(), SaleLimit: saleLimit,
			BasePricePaisa: cfg.BasePricePaisa, PriceOverridePaisa: cmd.PriceOverridePaisa, GstVerified: cmd.GstVerified,
			VerifiedVia: string(platformlead.ViaCall), ConsentAskedBy: cmd.VerifiedBy.String(), ConsentAt: now.UTC(),
			PublicNote: strings.TrimSpace(cmd.PublicNote), DoNotContactVersion: dncVersion,
			VerifiedByMembershipID: cmd.VerifiedBy.String(), OccurredAtUTC: now.UTC(),
		}
		if err := h.outboxEnq.EnqueueInTx(ctx, ev); err != nil {
			return fmt.Errorf("enqueue contact-verified: %w", err)
		}
		return nil
	})
	if err != nil {
		return VerifyUnverifiedContactResult{}, err
	}
	return VerifyUnverifiedContactResult{PlatformLeadID: leadID}, nil
}
