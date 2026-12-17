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
// A request already answered changes nothing and repeats the recorded answer: the ledger holds one entry per purchase, so the repository answers
// [leadaccount.ErrEntryExists] and nothing is written, whatever staff have changed since; the entry is read and its event sent again. A company without an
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
	var now time.Time
	return h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		var answer leadaccount.Answer
		err := h.accounts.UpdateByID(ctx, leadaccount.TenantID(cmd.TenantID.String()), func(a *leadaccount.LeadAccount) (bool, error) {
			// The clock is read inside the account lock, so the charge time follows the lock order, not the arrival order.
			now = h.now()
			var err error
			answer, err = a.Answer(cmd.PurchaseID.String(), cmd.ListPricePaisa, now)
			return err == nil, err
		})
		switch {
		case errors.Is(err, leadaccount.ErrEntryExists):
			// Answered before: nothing is charged or changed, and the recorded answer is sent again, so a purchase whose
			// answer was lost settles (ADR 0086 section 2). It is read from the ledger, never recomputed.
			e, rerr := h.accounts.GetEntryByPurchase(ctx, leadaccount.TenantID(cmd.TenantID.String()), cmd.PurchaseID.String())
			if rerr != nil {
				return fmt.Errorf("charge account: read the recorded answer: %w", rerr)
			}
			return h.enqueue(ctx, recordedAnswer(cmd, tenant, e, now))
		case err != nil:
			return fmt.Errorf("charge account: %w", err)
		}
		return h.enqueue(ctx, newAnswer(cmd, tenant, answer, now))
	})
}

func (h ChargeAccountHandler) enqueue(ctx context.Context, ev integrationevents.Event) error {
	if err := h.outboxEnq.EnqueueInTx(ctx, ev); err != nil {
		return fmt.Errorf("charge account: enqueue answer: %w", err)
	}
	return nil
}

// newAnswer is the event for the answer just given, with what the charge knows of the allowance.
func newAnswer(cmd ChargeAccountCommand, tenant uuid.UUID, a leadaccount.Answer, now time.Time) integrationevents.Event {
	if a.Declined() {
		return integrationevents.LeadPurchaseDeclinedV1{
			PurchaseID: cmd.PurchaseID.String(), TenantIDClaim: tenant, PlatformLeadID: cmd.PlatformLeadID.String(),
			Code: a.DeclinedCode, OccurredAtUTC: now.UTC(),
		}
	}
	c := a.Charge
	return integrationevents.LeadPurchaseChargedV1{
		PurchaseID: cmd.PurchaseID.String(), TenantIDClaim: tenant, PlatformLeadID: cmd.PlatformLeadID.String(),
		PricingMode: string(c.Mode), AmountPaisa: c.AmountPaisa, ListPricePaisa: c.ListPricePaisa,
		AllowanceTotal: c.AllowanceTotal, AllowanceLeft: c.AllowanceLeft, DailyCapReached: c.DailyCapReached, OccurredAtUTC: now.UTC(),
	}
}

// recordedAnswer is the event for an answer the ledger already holds, built from the entry alone.
func recordedAnswer(cmd ChargeAccountCommand, tenant uuid.UUID, e leadaccount.Entry, now time.Time) integrationevents.Event {
	if e.Kind == leadaccount.EntryDeclined {
		return integrationevents.LeadPurchaseDeclinedV1{
			PurchaseID: cmd.PurchaseID.String(), TenantIDClaim: tenant, PlatformLeadID: cmd.PlatformLeadID.String(),
			Code: e.Code, OccurredAtUTC: now.UTC(),
		}
	}
	mode := leadaccount.ModePaid
	if e.Kind == leadaccount.EntryComplimentaryUse {
		mode = leadaccount.ModeComplimentary
	}
	return integrationevents.LeadPurchaseChargedV1{
		PurchaseID: cmd.PurchaseID.String(), TenantIDClaim: tenant, PlatformLeadID: cmd.PlatformLeadID.String(),
		PricingMode: string(mode), AmountPaisa: e.AmountPaisa, ListPricePaisa: e.ListPricePaisa, OccurredAtUTC: now.UTC(),
	}
}
