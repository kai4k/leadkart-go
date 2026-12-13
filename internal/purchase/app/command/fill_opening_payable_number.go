package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
)

// FillOpeningPayableNumberCommand fills the number of an opening bill imported without one (lane OA round
// 1: the admin completes the import's gap in the product).
type FillOpeningPayableNumberCommand struct {
	TenantID         tenant.ID
	OpeningPayableID openingpayable.ID
	Number           string
}

// FillOpeningPayableNumberHandler runs the fill under the repository's transaction (TDL UpdateFn).
type FillOpeningPayableNumberHandler struct {
	openings openingpayable.Repository
	now      func() time.Time
}

// NewFillOpeningPayableNumberHandler wires the handler; now is the injected clock.
func NewFillOpeningPayableNumberHandler(openings openingpayable.Repository, now func() time.Time) FillOpeningPayableNumberHandler {
	if openings == nil || now == nil {
		panic("command: NewFillOpeningPayableNumberHandler openings and now required")
	}
	return FillOpeningPayableNumberHandler{openings: openings, now: now}
}

// Handle fills the number once: the same number again changes nothing. openingpayable.ErrNotFound → 404;
// ErrInvalid (empty, too long) and ErrNotABill → 422; completeness.ErrAlreadySet (a number already set is
// imported history) → 422 field_already_set; ErrDuplicate (the supplier's bill of that date holds the
// number) → 409.
func (h FillOpeningPayableNumberHandler) Handle(ctx context.Context, cmd FillOpeningPayableNumberCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("fill_opening_payable_number: tenant id required")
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
