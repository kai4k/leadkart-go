package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
)

// CancelOpeningReceivableCommand cancels an opening receivable typed wrong, so the right one can be imported.
type CancelOpeningReceivableCommand struct {
	TenantID            tenancy.ID
	OpeningReceivableID openingreceivable.ID
	Reason              string
	// Author is who cancels it: a member, or LeadKart's operator person.
	Author creditapplication.Author
}

// CancelOpeningReceivableHandler cancels in one tenant transaction under the customer's money lock.
type CancelOpeningReceivableHandler struct {
	uow      pg.TenantUnitOfWork
	money    MoneyLocker
	openings openingreceivable.Repository
	now      func() time.Time
}

// NewCancelOpeningReceivableHandler wires the handler; now is the injected clock.
func NewCancelOpeningReceivableHandler(uow pg.TenantUnitOfWork, money MoneyLocker, openings openingreceivable.Repository, now func() time.Time) CancelOpeningReceivableHandler {
	if uow == nil || money == nil || openings == nil || now == nil {
		panic("command: NewCancelOpeningReceivableHandler uow, money, openings and now required")
	}
	return CancelOpeningReceivableHandler{uow: uow, money: money, openings: openings, now: now}
}

// Handle cancels the entry once. Refusals: openingreceivable.ErrNotFound, ErrSettled (money has moved on
// it), ErrInvalid (the reason, the author).
func (h CancelOpeningReceivableHandler) Handle(ctx context.Context, cmd CancelOpeningReceivableCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("cancel opening receivable: tenant id required")
	}
	now := h.now()
	err := h.uow.WithinTenantTx(ctx, cmd.TenantID, func(ctx context.Context) error {
		// read once to learn whose money lock to take (an opening's customer never changes)
		seen, err := h.openings.GetByID(ctx, cmd.TenantID, cmd.OpeningReceivableID)
		if err != nil {
			return err
		}
		if err := h.money.LockMoney(ctx, cmd.TenantID, seen.CustomerLeadID()); err != nil {
			return err
		}
		moved, err := h.openings.GetMovedPaise(ctx, cmd.TenantID, cmd.OpeningReceivableID)
		if err != nil {
			return err
		}
		return h.openings.UpdateByID(ctx, cmd.TenantID, cmd.OpeningReceivableID, func(o *openingreceivable.OpeningReceivable) (bool, error) {
			return o.Cancel(cmd.Reason, cmd.Author.MembershipID, cmd.Author.OperatorPersonID, now, moved)
		})
	})
	if err != nil {
		return fmt.Errorf("cancel opening receivable: %w", err)
	}
	return nil
}
