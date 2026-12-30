package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
)

// CancelOpeningPayableCommand cancels an opening payable typed wrong, so the right one can be imported.
type CancelOpeningPayableCommand struct {
	TenantID         tenancy.ID
	OpeningPayableID openingpayable.ID
	Reason           string
	// Author is who cancels it: a member, or LeadKart's operator person.
	Author creditapplication.Author
}

// CancelOpeningPayableHandler cancels in one tenant transaction under the supplier's money lock.
type CancelOpeningPayableHandler struct {
	uow      pg.TenantUnitOfWork
	money    MoneyLocker
	openings openingpayable.Repository
	now      func() time.Time
}

// NewCancelOpeningPayableHandler wires the handler; now is the injected clock.
func NewCancelOpeningPayableHandler(uow pg.TenantUnitOfWork, money MoneyLocker, openings openingpayable.Repository, now func() time.Time) CancelOpeningPayableHandler {
	if uow == nil || money == nil || openings == nil || now == nil {
		panic("command: NewCancelOpeningPayableHandler uow, money, openings and now required")
	}
	return CancelOpeningPayableHandler{uow: uow, money: money, openings: openings, now: now}
}

// Handle cancels the entry once. Refusals: openingpayable.ErrNotFound, ErrCancelled, ErrSettled (money has
// touched it), ErrInvalid (the reason, the author).
func (h CancelOpeningPayableHandler) Handle(ctx context.Context, cmd CancelOpeningPayableCommand) error {
	if err := requireTenant("cancel opening payable", cmd.TenantID); err != nil {
		return err
	}
	now := h.now()
	err := h.uow.WithinTenantTx(ctx, cmd.TenantID, func(ctx context.Context) error {
		// read once to learn whose money lock to take (an opening's supplier never changes)
		seen, err := h.openings.GetByID(ctx, cmd.TenantID, cmd.OpeningPayableID)
		if err != nil {
			return err
		}
		if err := h.money.LockMoney(ctx, cmd.TenantID, seen.SupplierID()); err != nil {
			return err
		}
		return h.openings.UpdateByID(ctx, cmd.TenantID, cmd.OpeningPayableID, func(o *openingpayable.OpeningPayable) (bool, error) {
			return o.Cancel(cmd.Reason, cmd.Author.MembershipID, cmd.Author.OperatorPersonID, now)
		})
	})
	if err != nil {
		return fmt.Errorf("cancel opening payable: %w", err)
	}
	return nil
}
