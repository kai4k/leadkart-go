package command

import (
	"context"
	"errors"
	"fmt"
	"time"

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
	openings openingpayable.Repository
	bills    bill.Repository
	now      func() time.Time
}

// NewFillOpeningPayableNumberHandler wires the handler; now is the injected clock.
func NewFillOpeningPayableNumberHandler(openings openingpayable.Repository, bills bill.Repository, now func() time.Time) FillOpeningPayableNumberHandler {
	if openings == nil || bills == nil || now == nil {
		panic("command: NewFillOpeningPayableNumberHandler openings, bills and now required")
	}
	return FillOpeningPayableNumberHandler{openings: openings, bills: bills, now: now}
}

// Handle fills the number once: the same number again changes nothing. openingpayable.ErrNotFound → 404;
// ErrInvalid (empty, too long) and ErrNotABill → 422; completeness.ErrAlreadySet (a number already set is
// imported history) → 422 field_already_set; ErrDuplicate (the supplier's bill of that date holds the
// number, or a purchase bill holds the invoice) → 409.
//
// The duplicate is refused from an unlocked read before the entry is locked: the fill is a non-money write on a
// supplier's money row and must wait for nothing while it holds that row ([creditSettlement], R3). Locked first, its
// write would wait on uq_purchase_opening_payables_bill for a money write that rewrote the other entry while that
// write waited for this one (40P01). The unique index stays the backstop and answers the same refusal.
func (h FillOpeningPayableNumberHandler) Handle(ctx context.Context, cmd FillOpeningPayableNumberCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("fill_opening_payable_number: tenant id required")
	}
	if err := h.refuseDuplicate(ctx, cmd); err != nil {
		return fmt.Errorf("fill opening payable number: %w", err)
	}
	now := h.now()
	err := h.openings.UpdateByID(ctx, cmd.TenantID, cmd.OpeningPayableID, func(o *openingpayable.OpeningPayable) (bool, error) {
		return o.FillNumber(cmd.Number, now)
	})
	if err != nil {
		return fmt.Errorf("fill opening payable number: %w", err)
	}
	return nil
}

// refuseDuplicate answers [openingpayable.ErrDuplicate] when the fill would give a bill imported without its number
// one that another opening bill of the supplier holds on that date, read without a lock (an opening's supplier, kind
// and date never change). Every other refusal, and a fill that changes nothing, is the entry's own under its lock.
func (h FillOpeningPayableNumberHandler) refuseDuplicate(ctx context.Context, cmd FillOpeningPayableNumberCommand) error {
	seen, err := h.openings.GetByID(ctx, cmd.TenantID, cmd.OpeningPayableID)
	if err != nil {
		return err
	}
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
