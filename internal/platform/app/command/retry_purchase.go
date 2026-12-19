package command

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

// RetryPurchaseCommand is a company's "try again" on a purchase that is still pending (ADR 0086 section 5): the purchase,
// the lead it is on, and the company asking.
type RetryPurchaseCommand struct {
	PlatformLeadID platformlead.ID
	PurchaseID     platformlead.PurchaseID
	TenantID       platformlead.TenantID
}

// RetryPurchaseHandler is Try again (ADR 0086 section 5). On a pending purchase it restarts the stall clock and re-sends
// the request by its id, for a purchase whose request or answer never arrived: the company's account answers a purchase
// once (the ledger is unique on the purchase id, a refusal included) and repeats its recorded answer, so a purchase
// already answered is never charged twice. On a confirmed purchase it publishes LeadPurchasedV1 again from the record
// while the CRM's link is not recorded, and sends nothing once it is. The lead is read under its lock so what is
// re-sent is the purchase as it stands.
type RetryPurchaseHandler struct {
	uow       pg.UnitOfWork
	leads     platformlead.Repository
	outboxEnq OutboxEnqueuer
	now       func() time.Time
}

// NewRetryPurchaseHandler wires the handler.
func NewRetryPurchaseHandler(uow pg.UnitOfWork, leads platformlead.Repository, outboxEnq OutboxEnqueuer, now func() time.Time) RetryPurchaseHandler {
	if now == nil {
		panic("command: NewRetryPurchaseHandler now required")
	}
	return RetryPurchaseHandler{uow: uow, leads: leads, outboxEnq: outboxEnq, now: now}
}

// Handle answers the retry. A purchase that is not the company's is [platformlead.ErrPurchaseNotFound]; one that is
// failed is [platformlead.ErrPurchaseSettled].
func (h RetryPurchaseHandler) Handle(ctx context.Context, cmd RetryPurchaseCommand) error {
	now := h.now()
	return h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		var ev integrationevents.Event
		err := h.leads.UpdateByID(ctx, cmd.PlatformLeadID, func(l *platformlead.PlatformLead) (bool, error) {
			p, ok := l.Purchase(cmd.PurchaseID)
			if !ok || p.TenantID() != cmd.TenantID {
				return false, platformlead.ErrPurchaseNotFound
			}
			switch p.State() {
			case platformlead.PurchaseConfirmed:
				// the answer was final; only its hop to the buyer's CRM may have been lost. Once the CRM's link is recorded
				// there is nothing to send. While it is missing, send the recorded purchase again (the CRM ingests by
				// purchase id, so it lands once)
				if p.CRMLeadID() != "" {
					return false, nil
				}
				var amount int64
				if a := p.AmountPaisa(); a != nil {
					amount = *a
				}
				purchased, err := purchasedEvent(l, p, p.PricingMode(), amount, now)
				ev = purchased
				return false, err
			case platformlead.PurchaseFailed:
				return false, fmt.Errorf("%w: purchase %s failed", platformlead.ErrPurchaseSettled, cmd.PurchaseID)
			case platformlead.PurchasePending:
			}
			tenant, err := uuid.Parse(p.TenantID().String())
			if err != nil {
				return false, fmt.Errorf("tenant id: %w", err)
			}
			requested := integrationevents.LeadPurchaseRequestedV1{
				PurchaseID: p.ID().String(), TenantIDClaim: tenant, PlatformLeadID: l.ID().String(),
				RequestedByMembershipID: p.MembershipID().String(), ListPricePaisa: p.ListPricePaisa(), AssignToMembershipID: p.AssignToMembershipID().String(),
				OccurredAtUTC: now.UTC(),
			}
			ev = requested
			// the stall clock restarts: the purchase is not stalled again for another stall bound
			return true, l.ResendPurchase(cmd.PurchaseID, now)
		})
		if err != nil {
			return fmt.Errorf("retry purchase: %w", err)
		}
		if ev == nil {
			return nil
		}
		if err := h.outboxEnq.EnqueueInTx(ctx, ev); err != nil {
			return fmt.Errorf("retry purchase: enqueue request: %w", err)
		}
		return nil
	})
}
