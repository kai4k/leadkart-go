package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
)

// FillOpeningPayableNumberCommand fills the number of an opening bill imported without one (lane OA round
// 1: the admin completes the import's gap in the product).
type FillOpeningPayableNumberCommand struct {
	TenantID         tenancy.ID
	OpeningPayableID openingpayable.ID
	Number           string
}

// FillOpeningPayableNumberHandler runs the fill under the repository's transaction (TDL UpdateFn).
type FillOpeningPayableNumberHandler struct {
	uow      pg.TenantUnitOfWork
	money    MoneyLocker
	openings openingpayable.Repository
	bills    bill.Repository
	now      func() time.Time
}

// NewFillOpeningPayableNumberHandler wires the handler; now is the injected clock.
func NewFillOpeningPayableNumberHandler(uow pg.TenantUnitOfWork, money MoneyLocker, openings openingpayable.Repository, bills bill.Repository, now func() time.Time) FillOpeningPayableNumberHandler {
	if uow == nil || money == nil || openings == nil || bills == nil || now == nil {
		panic("command: NewFillOpeningPayableNumberHandler uow, money, openings, bills and now required")
	}
	return FillOpeningPayableNumberHandler{uow: uow, money: money, openings: openings, bills: bills, now: now}
}

// Handle fills the number once: the same number again changes nothing. openingpayable.ErrNotFound → 404;
// ErrInvalid (empty, too long) and ErrNotABill → 422; completeness.ErrAlreadySet (a number already set is
// imported history) → 422 field_already_set; ErrDuplicate (the supplier's bill of that date holds the
// number, or a purchase bill holds the invoice) → 409.
//
// A duplicate already on the books is refused from an unlocked read, waiting for no one. The fill then takes the
// supplier's money lock and reads again, so a bill entered meanwhile is seen. The money lock comes before the entry's
// row, as for every money write ([creditSettlement], R3): taken in that order the fill cannot deadlock one on
// uq_purchase_opening_payables_bill. The index stays the backstop and answers the same refusal.
func (h FillOpeningPayableNumberHandler) Handle(ctx context.Context, cmd FillOpeningPayableNumberCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("fill_opening_payable_number: tenant id required")
	}
	// whose money lock to take: an opening's supplier never changes
	seen, err := h.openings.GetByID(ctx, cmd.TenantID, cmd.OpeningPayableID)
	if err != nil {
		return fmt.Errorf("fill opening payable number: %w", err)
	}
	if err := h.refuseDuplicate(ctx, cmd, seen); err != nil {
		return fmt.Errorf("fill opening payable number: %w", err)
	}
	now := h.now()
	err = h.uow.WithinTenantTx(ctx, cmd.TenantID, func(ctx context.Context) error {
		if err := h.money.LockMoney(ctx, cmd.TenantID, seen.SupplierID()); err != nil {
			return err
		}
		current, err := h.openings.GetByID(ctx, cmd.TenantID, cmd.OpeningPayableID)
		if err != nil {
			return err
		}
		if err := h.refuseDuplicate(ctx, cmd, current); err != nil {
			return err
		}
		return h.openings.UpdateByID(ctx, cmd.TenantID, cmd.OpeningPayableID, func(o *openingpayable.OpeningPayable) (bool, error) {
			return o.FillNumber(cmd.Number, now)
		})
	})
	if err != nil {
		return fmt.Errorf("fill opening payable number: %w", err)
	}
	return nil
}

// refuseDuplicate answers [openingpayable.ErrDuplicate] when the fill would give a bill imported without its number
// one that another opening bill of the supplier holds on that date, or that a purchase bill holds. Every other refusal, and a fill that changes nothing, is the entry's own under its lock.
func (h FillOpeningPayableNumberHandler) refuseDuplicate(ctx context.Context, cmd FillOpeningPayableNumberCommand, seen *openingpayable.OpeningPayable) error {
	if seen.Kind() != openingpayable.KindBill || seen.Number() != "" {
		return nil
	}
	key := openingpayable.KeyOf(seen.SupplierID(), openingpayable.KindBill, cmd.Number, seen.BillDate())
	if !key.Unique() {
		return nil
	}
	billed, err := h.bills.ExistsInvoice(ctx, cmd.TenantID, seen.SupplierID(), bill.InvoiceKey(key.Number), bill.FiscalYear(key.BillDate))
	if err != nil {
		return err
	}
	if billed {
		return fmt.Errorf("%w: a purchase bill holds invoice %q", openingpayable.ErrDuplicate, key.Number)
	}
	taken, err := h.openings.ListIDsByKey(ctx, cmd.TenantID, []openingpayable.Key{key})
	if err != nil {
		return err
	}
	if id, ok := taken[key]; ok && id != seen.ID() {
		return fmt.Errorf("%w: opening payable %s holds number %q of %s", openingpayable.ErrDuplicate, id, key.Number, key.BillDate.Format(time.DateOnly))
	}
	return nil
}
