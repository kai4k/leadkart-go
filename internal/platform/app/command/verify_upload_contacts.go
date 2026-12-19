package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/domain/contactupload"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/verificationcall"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

// UploadContactLister is the read side of an approval, declared with its consumer: the ids, in id order after the cursor, of an
// upload's contacts created at or before createdThrough (the approval's time) and still in the queue (new, in call, busy) whose number is not marked do-not-contact.
type UploadContactLister interface {
	OpenContactIDs(ctx context.Context, upload contactupload.ID, createdThrough time.Time, after unverifiedcontact.ID, limit int) ([]unverifiedcontact.ID, error)
}

// VerifyUploadContactCommand verifies one contact of an approved upload with the approval's terms.
type VerifyUploadContactCommand struct {
	ContactID          unverifiedcontact.ID
	UploadID           contactupload.ID
	Tier               platformlead.Tier
	SaleLimit          *int
	PriceOverridePaisa *int64
	ApprovedBy         unverifiedcontact.MembershipID
}

// VerifyUploadContactHandler verifies one contact of an approved upload (marketplace D15): ONE aggregate, the contact, in its own
// transaction (design call 27). It stores the lead's id on the contact and enqueues platform.contact_verified.v1 with
// verified_via = batch and no consent (the contact was never called), so the lead is written by the same subscriber a call-verified
// contact's is. A contact that is not the upload's, that left the queue (verified or rejected) or whose number is marked do-not-contact
// is skipped: nothing is written or sent, which makes the approval's event safe to deliver again. A contact whose latest consent answer on a call
// is No is skipped too, decided under the same lock (a contact that said No is never published), and stays in the queue.
type VerifyUploadContactHandler struct {
	uow       pg.UnitOfWork
	contacts  unverifiedcontact.Repository
	calls     verificationcall.Repository
	tiers     TierReader
	outboxEnq OutboxEnqueuer
	now       func() time.Time
	newLeadID func() platformlead.ID
}

// NewVerifyUploadContactHandler wires the handler; every dependency is required.
func NewVerifyUploadContactHandler(
	uow pg.UnitOfWork, contacts unverifiedcontact.Repository, calls verificationcall.Repository, tiers TierReader, outboxEnq OutboxEnqueuer, now func() time.Time, newLeadID func() platformlead.ID,
) VerifyUploadContactHandler {
	if uow == nil || contacts == nil || calls == nil || tiers == nil || outboxEnq == nil || now == nil || newLeadID == nil {
		panic("command: NewVerifyUploadContactHandler all dependencies required")
	}
	return VerifyUploadContactHandler{uow: uow, contacts: contacts, calls: calls, tiers: tiers, outboxEnq: outboxEnq, now: now, newLeadID: newLeadID}
}

// UploadContactOutcome is what one contact of an approval came to.
type UploadContactOutcome string

const (
	// UploadContactVerified means the contact was verified and its lead's publish enqueued.
	UploadContactVerified UploadContactOutcome = "verified"
	// UploadContactSkipped means the contact is not the upload's, left the queue or is marked do-not-contact; nothing was written.
	UploadContactSkipped UploadContactOutcome = "skipped"
	// UploadContactDeclinedOnCall means the contact answered No to the consent question on a call; nothing was written, and it stays in the queue.
	UploadContactDeclinedOnCall UploadContactOutcome = "declined_on_call"
)

// Handle verifies the contact, or skips it; it answers which.
func (h VerifyUploadContactHandler) Handle(ctx context.Context, cmd VerifyUploadContactCommand) (UploadContactOutcome, error) {
	cfg, err := h.tiers.GetTier(ctx, cmd.Tier)
	if err != nil {
		return "", fmt.Errorf("resolve tier: %w", err)
	}
	saleLimit := cfg.DefaultSaleLimit
	if cmd.SaleLimit != nil {
		saleLimit = *cmd.SaleLimit
	}
	leadID := h.newLeadID()
	now := h.now()
	outcome := UploadContactSkipped
	err = h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		var dncVersion int64
		err := h.contacts.UpdateByID(ctx, cmd.ContactID, func(c *unverifiedcontact.UnverifiedContact) (bool, error) {
			// Decided under the contact's lock, so a call or a mark that landed first is honoured.
			if c.UploadID() != cmd.UploadID.String() || c.DoNotContact().On {
				return false, nil
			}
			switch c.State() {
			case unverifiedcontact.StateVerified, unverifiedcontact.StateRejected:
				return false, nil
			case unverifiedcontact.StateNew, unverifiedcontact.StateInCall, unverifiedcontact.StateBusy:
			}
			if declined, err := declinedOnCall(ctx, h.calls, cmd.ContactID); err != nil {
				return false, err
			} else if declined {
				outcome = UploadContactDeclinedOnCall
				return false, nil
			}
			if c.State() != unverifiedcontact.StateInCall {
				if err := c.StartCall(now); err != nil {
					return false, err
				}
			}
			dncVersion = c.DoNotContact().Version
			outcome = UploadContactVerified
			return true, c.MarkVerified(leadID.String(), cmd.ApprovedBy, now)
		})
		if err != nil {
			if errors.Is(err, unverifiedcontact.ErrNotFound) {
				return ErrContactNotFound
			}
			return fmt.Errorf("verify upload contact: %w", err)
		}
		if outcome != UploadContactVerified {
			return nil
		}
		ev := integrationevents.ContactVerifiedV1{
			ContactID: cmd.ContactID.String(), PlatformLeadID: leadID.String(), Tier: cmd.Tier.String(), SaleLimit: saleLimit,
			BasePricePaisa: cfg.BasePricePaisa, PriceOverridePaisa: cmd.PriceOverridePaisa, VerifiedVia: string(platformlead.ViaBatch),
			DoNotContactVersion: dncVersion, VerifiedByMembershipID: cmd.ApprovedBy.String(), OccurredAtUTC: now.UTC(),
		}
		if err := h.outboxEnq.EnqueueInTx(ctx, ev); err != nil {
			return fmt.Errorf("enqueue contact-verified: %w", err)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return outcome, nil
}

// maxFailuresReported bounds how many failed contacts a run's error names.
const maxFailuresReported = 20

// VerifyUploadContactsHandler runs an approval: it pages the upload's open contacts and verifies each in its own transaction. A
// contact that fails does not stop the run: the others are verified and the run ends with an error naming the failed ones (the event is delivered again, and the ones done are skipped); a contact that was
// called, verified or marked meanwhile is skipped by [VerifyUploadContactHandler]. The run is idempotent.
type VerifyUploadContactsHandler struct {
	lister   UploadContactLister
	verify   VerifyUploadContactHandler
	pageSize int
}

// NewVerifyUploadContactsHandler wires the handler; pageSize is how many contacts one read of the upload returns.
func NewVerifyUploadContactsHandler(lister UploadContactLister, verify VerifyUploadContactHandler, pageSize int) VerifyUploadContactsHandler {
	if lister == nil || pageSize < 1 {
		panic("command: NewVerifyUploadContactsHandler lister and page size required")
	}
	return VerifyUploadContactsHandler{lister: lister, verify: verify, pageSize: pageSize}
}

// Handle verifies every open contact of the approved upload.
func (h VerifyUploadContactsHandler) Handle(ctx context.Context, ev integrationevents.ContactUploadApprovedV1) error {
	upload := contactupload.ID(ev.UploadID)
	var after unverifiedcontact.ID
	var failed []error
	for {
		page, err := h.lister.OpenContactIDs(ctx, upload, ev.OccurredAtUTC, after, h.pageSize)
		if err != nil {
			return fmt.Errorf("verify upload contacts: list open contacts: %w", err)
		}
		for _, id := range page {
			_, err := h.verify.Handle(ctx, VerifyUploadContactCommand{
				ContactID: id, UploadID: upload, Tier: platformlead.Tier(ev.Tier), SaleLimit: ev.SaleLimit, PriceOverridePaisa: ev.PriceOverridePaisa,
				ApprovedBy: unverifiedcontact.MembershipID(ev.ByMembershipID),
			})
			if err != nil {
				if ctx.Err() != nil {
					return fmt.Errorf("verify upload contacts: %w", ctx.Err())
				}
				// one contact that cannot be verified must not stall the others: the run goes on and the failure is returned at its end
				failed = append(failed, fmt.Errorf("contact %s: %w", id, err))
			}
			after = id
		}
		if len(page) < h.pageSize {
			if len(failed) > 0 {
				return fmt.Errorf("verify upload contacts: %d contacts failed: %w", len(failed), errors.Join(failed[:min(len(failed), maxFailuresReported)]...))
			}
			return nil
		}
	}
}
