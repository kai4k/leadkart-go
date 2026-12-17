package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

// ConfirmPurchaseCommand is the account's charge (LeadPurchaseChargedV1) as the lead sees it.
type ConfirmPurchaseCommand struct {
	PlatformLeadID platformlead.ID
	PurchaseID     platformlead.PurchaseID
	PricingMode    string
	AmountPaisa    int64
}

// ConfirmPurchaseHandler is the lead's step when the account charged: pending becomes confirmed and LeadPurchasedV1
// (the lead's snapshot, the tier, the charge and what the buyer asked for) is committed with it. Repeating the answer
// is a no-op that enqueues nothing; confirming a purchase the account declined is [platformlead.ErrPurchaseSettled]
// (ruling 8: an error, a dead letter a person can see, never a silent no-op).
type ConfirmPurchaseHandler struct {
	uow       pg.UnitOfWork
	leads     platformlead.Repository
	outboxEnq OutboxEnqueuer
	now       func() time.Time
}

// NewConfirmPurchaseHandler wires the handler.
func NewConfirmPurchaseHandler(uow pg.UnitOfWork, leads platformlead.Repository, outboxEnq OutboxEnqueuer, now func() time.Time) ConfirmPurchaseHandler {
	if now == nil {
		panic("command: NewConfirmPurchaseHandler now required")
	}
	return ConfirmPurchaseHandler{uow: uow, leads: leads, outboxEnq: outboxEnq, now: now}
}

// Handle confirms the purchase.
func (h ConfirmPurchaseHandler) Handle(ctx context.Context, cmd ConfirmPurchaseCommand) error {
	now := h.now()
	return h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		var ev integrationevents.LeadPurchasedV1
		var changed bool
		err := h.leads.UpdateByID(ctx, cmd.PlatformLeadID, func(l *platformlead.PlatformLead) (bool, error) {
			var err error
			changed, err = l.ConfirmPurchase(cmd.PurchaseID, cmd.PricingMode, cmd.AmountPaisa, now)
			if err != nil || !changed {
				return changed, err
			}
			var buildErr error
			p, ok := l.Purchase(cmd.PurchaseID)
			if !ok {
				return false, platformlead.ErrPurchaseNotFound
			}
			ev, buildErr = purchasedEvent(l, p, cmd.PricingMode, cmd.AmountPaisa, now)
			return changed, buildErr
		})
		if err != nil {
			return fmt.Errorf("confirm purchase: %w", err)
		}
		if !changed {
			return nil
		}
		if err := h.outboxEnq.EnqueueInTx(ctx, ev); err != nil {
			return fmt.Errorf("confirm purchase: enqueue lead-purchased: %w", err)
		}
		return nil
	})
}

// FailPurchaseCommand is the account's refusal (LeadPurchaseDeclinedV1) as the lead sees it.
type FailPurchaseCommand struct {
	PlatformLeadID platformlead.ID
	PurchaseID     platformlead.PurchaseID
	Code           string
}

// FailPurchaseHandler is the lead's step when the account declined: pending becomes failed with the code and the slot is
// released; the repository publishes LeadPurchaseFailedV1 in the same transaction. Repeating the answer is a no-op;
// failing a purchase the account charged is [platformlead.ErrPurchaseSettled] (ruling 8).
type FailPurchaseHandler struct {
	leads platformlead.Repository
	now   func() time.Time
}

// NewFailPurchaseHandler wires the handler.
func NewFailPurchaseHandler(leads platformlead.Repository, now func() time.Time) FailPurchaseHandler {
	if now == nil {
		panic("command: NewFailPurchaseHandler now required")
	}
	return FailPurchaseHandler{leads: leads, now: now}
}

// Handle fails the purchase.
func (h FailPurchaseHandler) Handle(ctx context.Context, cmd FailPurchaseCommand) error {
	now := h.now()
	err := h.leads.UpdateByID(ctx, cmd.PlatformLeadID, func(l *platformlead.PlatformLead) (bool, error) {
		return l.FailPurchase(cmd.PurchaseID, cmd.Code, now)
	})
	if err != nil {
		if errors.Is(err, platformlead.ErrNotFound) {
			return fmt.Errorf("fail purchase: lead %s: %w", cmd.PlatformLeadID, err)
		}
		return fmt.Errorf("fail purchase: %w", err)
	}
	return nil
}

// purchasedEvent is LeadPurchasedV1 for a purchase the lead has just confirmed, built from the aggregate the
// transaction holds (a plain read of the lead does not carry its purchases).
func purchasedEvent(l *platformlead.PlatformLead, p *platformlead.LeadPurchase, mode string, amountPaisa int64, now time.Time) (integrationevents.LeadPurchasedV1, error) {
	tenant, err := uuid.Parse(p.TenantID().String())
	if err != nil {
		return integrationevents.LeadPurchasedV1{}, fmt.Errorf("tenant id: %w", err)
	}
	at := now
	if c := p.ConfirmedAt(); c != nil {
		at = *c // a repeat carries the time the purchase was confirmed, not the time it was repeated
	}
	ev := integrationevents.LeadPurchasedV1{
		PurchaseID: p.ID().String(), TenantIDClaim: tenant, PlatformLeadID: l.ID().String(), PurchasedAt: at.UTC(),
		PurchasedByMembershipID: p.MembershipID().String(), AmountPaisa: amountPaisa, Tier: l.Tier().String(),
		PricingMode: mode, ListPricePaisa: p.ListPricePaisa(), LeadSnapshot: integrationevents.SnapshotFromForm(l.Form()),
	}
	if a := p.AssignTo(); a != nil {
		ev.AssignToMembershipID = a.String()
	}
	return ev, nil
}
