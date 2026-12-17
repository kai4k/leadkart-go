package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

// ChargeAccountCommand is the company's purchase request as the account sees it (LeadPurchaseRequestedV1).
type ChargeAccountCommand struct {
	PurchaseID     platformlead.PurchaseID
	PlatformLeadID platformlead.ID
	TenantID       platformlead.TenantID
	ListPricePaisa int64
}

// ChargeAccountHandler is the account's step of the purchase saga (ADR 0086): it answers a purchase request once and for
// all, in its own transaction on the account alone (two locks never meet: the lead is another transaction). The answer
// is a charge, or a refusal the ledger records like a charge (ruling 7); either is committed with its event.
//
// A request already answered is a no-op: the ledger holds one entry per purchase, so the repository answers
// [leadaccount.ErrEntryExists] and nothing is written or enqueued, whatever staff have changed since. A company without an
// account is an error (the account is created when the company registers), and so is a malformed request: neither is an
// answer, and the dead letter stays visible.
type ChargeAccountHandler struct {
	uow       pg.UnitOfWork
	accounts  leadaccount.Repository
	outboxEnq OutboxEnqueuer
	now       func() time.Time
}

// NewChargeAccountHandler wires the handler.
func NewChargeAccountHandler(uow pg.UnitOfWork, accounts leadaccount.Repository, outboxEnq OutboxEnqueuer, now func() time.Time) ChargeAccountHandler {
	if now == nil {
		panic("command: NewChargeAccountHandler now required")
	}
	return ChargeAccountHandler{uow: uow, accounts: accounts, outboxEnq: outboxEnq, now: now}
}

// Handle answers the request.
func (h ChargeAccountHandler) Handle(ctx context.Context, cmd ChargeAccountCommand) error {
	tenant, err := uuid.Parse(cmd.TenantID.String())
	if err != nil {
		return fmt.Errorf("charge account: tenant id: %w", err)
	}
	now := h.now()
	return h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		var answer leadaccount.Answer
		err := h.accounts.UpdateByID(ctx, leadaccount.TenantID(cmd.TenantID.String()), func(a *leadaccount.LeadAccount) (bool, error) {
			var err error
			answer, err = a.Answer(cmd.PurchaseID.String(), cmd.ListPricePaisa, now)
			return err == nil, err
		})
		switch {
		case errors.Is(err, leadaccount.ErrEntryExists):
			return nil // answered before: the replay changes nothing and enqueues nothing
		case err != nil:
			return fmt.Errorf("charge account: %w", err)
		}
		var ev integrationevents.Event
		if answer.Declined() {
			ev = integrationevents.LeadPurchaseDeclinedV1{
				PurchaseID: cmd.PurchaseID.String(), TenantIDClaim: tenant, PlatformLeadID: cmd.PlatformLeadID.String(),
				Code: answer.DeclinedCode, OccurredAtUTC: now.UTC(),
			}
		} else {
			ev = integrationevents.LeadPurchaseChargedV1{
				PurchaseID: cmd.PurchaseID.String(), TenantIDClaim: tenant, PlatformLeadID: cmd.PlatformLeadID.String(),
				PricingMode: string(answer.Charge.Mode), AmountPaisa: answer.Charge.AmountPaisa, OccurredAtUTC: now.UTC(),
			}
		}
		if err := h.outboxEnq.EnqueueInTx(ctx, ev); err != nil {
			return fmt.Errorf("charge account: enqueue answer: %w", err)
		}
		return nil
	})
}
