package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

// PublishLeadCommand is a verified contact's event: what its lead is published with.
type PublishLeadCommand struct {
	Event integrationevents.ContactVerifiedV1
}

// PublishLeadHandler writes the marketplace lead of a verified contact: ONE aggregate, the lead (design call 27). It reads the
// contact's form (a verified contact no longer changes), builds the lead with the id the verify minted and the facts the event
// carries (their snapshot is the verifier's moment, not today's tier), and enqueues platform.lead_verified.v1. A lead that exists,
// by that id or for that contact, is a replay: nothing is written or sent.
type PublishLeadHandler struct {
	uow       pg.UnitOfWork
	contacts  unverifiedcontact.Repository
	mobiles   unverifiedcontact.MobileClaimer
	leads     platformlead.Repository
	outboxEnq OutboxEnqueuer
	now       func() time.Time
}

// NewPublishLeadHandler wires the handler. now is the fallback for an event that carries no time.
func NewPublishLeadHandler(uow pg.UnitOfWork, contacts unverifiedcontact.Repository, mobiles unverifiedcontact.MobileClaimer, leads platformlead.Repository, outboxEnq OutboxEnqueuer, now func() time.Time) PublishLeadHandler {
	if now == nil || mobiles == nil {
		panic("command: NewPublishLeadHandler now and mobiles required")
	}
	return PublishLeadHandler{uow: uow, contacts: contacts, mobiles: mobiles, leads: leads, outboxEnq: outboxEnq, now: now}
}

// Handle publishes the lead of the event's contact.
func (h PublishLeadHandler) Handle(ctx context.Context, cmd PublishLeadCommand) error {
	ev := cmd.Event
	at := ev.OccurredAtUTC
	if at.IsZero() {
		at = h.now()
	}
	return h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		c, err := h.contacts.GetByID(ctx, unverifiedcontact.ID(ev.ContactID))
		if err != nil {
			if errors.Is(err, unverifiedcontact.ErrNotFound) {
				return ErrContactNotFound
			}
			return fmt.Errorf("publish lead: load contact: %w", err)
		}
		if c.State() != unverifiedcontact.StateVerified {
			return fmt.Errorf("publish lead: contact %s is %s, not verified: %w", ev.ContactID, c.State(), ErrContactAlreadyTerminal)
		}
		// The number's register lock, then the number's mark as it stands now: a mark committed after the verify is honoured, and one
		// that arrives during this transaction waits for it, so its follower finds the lead. A refusal here is the mark itself, which is
		// read below; a live holder is the contact's own lead or contact and is not this step's question.
		if _, _, err := h.mobiles.Claim(ctx, c.Form().MobileE164(), c.ID()); err != nil && !errors.Is(err, unverifiedcontact.ErrDoNotContact) {
			return fmt.Errorf("publish lead: lock number: %w", err)
		}
		c, err = h.contacts.GetByID(ctx, c.ID())
		if err != nil {
			return fmt.Errorf("publish lead: reload contact: %w", err)
		}
		mark := c.DoNotContact()
		verifiedBy := unverifiedcontact.MembershipID(ev.VerifiedByMembershipID)
		publish := platformlead.Publish{
			Tier: platformlead.Tier(ev.Tier), SaleLimit: ev.SaleLimit, BasePricePaisa: ev.BasePricePaisa, PriceOverridePaisa: ev.PriceOverridePaisa,
			GstVerified: ev.GstVerified, VerifiedVia: platformlead.VerifiedVia(ev.VerifiedVia), PublicNote: ev.PublicNote,
			DoNotContactVersion: mark.Version, DoNotContactOn: mark.On,
		}
		if ev.ConsentAskedBy != "" {
			publish.Consent = &platformlead.Consent{AskedBy: unverifiedcontact.MembershipID(ev.ConsentAskedBy), At: ev.ConsentAt}
		}
		lead, err := platformlead.NewFromUnverifiedContact(platformlead.ID(ev.PlatformLeadID), unverifiedcontact.ID(ev.ContactID), c.Form(), verifiedBy, publish, at)
		if err != nil {
			return fmt.Errorf("publish lead: construct: %w", err)
		}
		if err := h.leads.Add(ctx, lead); err != nil {
			if errors.Is(err, platformlead.ErrExists) {
				return nil // a replay: the lead is already published
			}
			return fmt.Errorf("publish lead: persist: %w", err)
		}
		lv := integrationevents.LeadVerifiedV1{
			PlatformLeadID: ev.PlatformLeadID, VerifiedAt: at.UTC(), VerifiedByMembershipID: ev.VerifiedByMembershipID,
			LeadSnapshot: integrationevents.SnapshotFromForm(c.Form()),
		}
		if err := h.outboxEnq.EnqueueInTx(ctx, lv); err != nil {
			return fmt.Errorf("publish lead: enqueue lead-verified: %w", err)
		}
		return nil
	})
}
