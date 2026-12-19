package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/verificationcall"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

// ReverifyContactCommand is staff's second verification of a published lead: they called its contact again and asked the one consent
// question.
type ReverifyContactCommand struct {
	LeadID       platformlead.ID
	ConsentGiven bool
	Notes        string
	By           unverifiedcontact.MembershipID
}

// ReverifyContactHandler logs the call, with the consent answer, on the lead's source contact and enqueues
// platform.contact_reverified.v1: ONE aggregate, the contact (with its calls), in one transaction. The lead is moved by
// [ReverifyLeadHandler], driven by the event. The lead is only read, for the contact it came from.
type ReverifyContactHandler struct {
	uow       pg.UnitOfWork
	leads     platformlead.Repository
	contacts  unverifiedcontact.Repository
	calls     verificationcall.Repository
	outboxEnq OutboxEnqueuer
	now       func() time.Time
	newCallID func() verificationcall.ID
}

// NewReverifyContactHandler wires the handler; every dependency is required.
func NewReverifyContactHandler(
	uow pg.UnitOfWork, leads platformlead.Repository, contacts unverifiedcontact.Repository, calls verificationcall.Repository,
	outboxEnq OutboxEnqueuer, now func() time.Time, newCallID func() verificationcall.ID,
) ReverifyContactHandler {
	if uow == nil || leads == nil || contacts == nil || calls == nil || outboxEnq == nil || now == nil || newCallID == nil {
		panic("command: NewReverifyContactHandler all dependencies required")
	}
	return ReverifyContactHandler{uow: uow, leads: leads, contacts: contacts, calls: calls, outboxEnq: outboxEnq, now: now, newCallID: newCallID}
}

// Handle logs the call and enqueues the event. A staff who did not get the contact's consent has nothing to verify again: 422
// consent_given / consent_required.
func (h ReverifyContactHandler) Handle(ctx context.Context, cmd ReverifyContactCommand) (verificationcall.ID, error) {
	if !cmd.ConsentGiven {
		return "", fieldcheck.Invalid(platformlead.ErrInvalid, "consent_given", "consent_required", "a verified lead needs the contact's consent to share its details")
	}
	lead, err := h.leads.GetByID(ctx, cmd.LeadID)
	if err != nil {
		if errors.Is(err, platformlead.ErrNotFound) {
			return "", err
		}
		return "", fmt.Errorf("reverify: read lead: %w", err)
	}
	contactID := lead.SourceContactID()
	callID, now := h.newCallID(), h.now()
	err = h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		err := h.contacts.UpdateByID(ctx, contactID, func(c *unverifiedcontact.UnverifiedContact) (bool, error) {
			// a marked number takes no call; nothing else of the contact changes
			return false, c.RefuseCall()
		})
		if err != nil {
			return fmt.Errorf("reverify contact: %w", err)
		}
		call, err := verificationcall.New(callID, contactID, verificationcall.OutcomeVerified, cmd.Notes, time.Time{}, time.Time{}, cmd.By, now)
		if err != nil {
			return fmt.Errorf("construct call: %w", err)
		}
		if err := call.RecordConsent(true); err != nil {
			return fmt.Errorf("record consent: %w", err)
		}
		if err := h.calls.Add(ctx, call); err != nil {
			return fmt.Errorf("persist call: %w", err)
		}
		ev := integrationevents.ContactReverifiedV1{
			ContactID: contactID.String(), PlatformLeadID: cmd.LeadID.String(), CallID: callID.String(),
			ConsentAskedBy: cmd.By.String(), ConsentAt: now.UTC(), OccurredAtUTC: now.UTC(),
		}
		if err := h.outboxEnq.EnqueueInTx(ctx, ev); err != nil {
			return fmt.Errorf("enqueue contact-reverified: %w", err)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return callID, nil
}
