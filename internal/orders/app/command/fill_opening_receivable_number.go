package command

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
)

// FillOpeningReceivableNumberCommand fills the number of an opening bill imported without one (lane OA
// round 1: the admin completes the import's gap in the product).
type FillOpeningReceivableNumberCommand struct {
	TenantID            tenant.ID
	OpeningReceivableID openingreceivable.ID
	Number              string
}

// FillOpeningReceivableNumberHandler runs the fill under the repository's transaction (TDL UpdateFn).
type FillOpeningReceivableNumberHandler struct {
	openings openingreceivable.Repository
}

// NewFillOpeningReceivableNumberHandler wires the handler.
func NewFillOpeningReceivableNumberHandler(openings openingreceivable.Repository) FillOpeningReceivableNumberHandler {
	if openings == nil {
		panic("command: NewFillOpeningReceivableNumberHandler openings required")
	}
	return FillOpeningReceivableNumberHandler{openings: openings}
}

// Handle fills the number once: the same number again changes nothing. openingreceivable.ErrNotFound →
// 404; ErrInvalid (empty, too long) and ErrNotABill → 422; completeness.ErrAlreadySet (a number already
// set is imported history) → 422 field_already_set; ErrDuplicate (the customer's bill of that date holds
// the number) → 409.
func (h FillOpeningReceivableNumberHandler) Handle(ctx context.Context, cmd FillOpeningReceivableNumberCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("fill_opening_receivable_number: tenant id required")
	}
	err := h.openings.UpdateByID(ctx, cmd.TenantID, cmd.OpeningReceivableID, func(o *openingreceivable.OpeningReceivable) (bool, error) {
		return o.FillNumber(cmd.Number)
	})
	if err != nil {
		return fmt.Errorf("fill opening receivable number: %w", err)
	}
	return nil
}
