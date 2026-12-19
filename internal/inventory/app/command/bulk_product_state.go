package command

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// MaxBulkProducts is the most medicines one bulk call takes.
const MaxBulkProducts = 200

// Why a bulk call skipped a medicine.
const (
	SkipProductNotFound  = "product_not_found"
	SkipProductUnchanged = "unchanged"
	SkipProductFailed    = "internal_error"
)

// ErrBulkTooManyProducts is a bulk call naming more than [MaxBulkProducts].
var ErrBulkTooManyProducts = fmt.Errorf("%w: at most %d medicines per call", product.ErrInvalid, MaxBulkProducts)

// BulkProductStateCommand makes the named medicines active (Active) or inactive.
type BulkProductStateCommand struct {
	TenantID          tenant.ID
	ProductIDs        []product.ID
	Active            bool
	ActorMembershipID membership.ID
}

// SkippedProduct is a medicine a bulk call did not change, with why. Err is the failure behind
// [SkipProductFailed], for the log.
type SkippedProduct struct {
	ID   product.ID
	Code string
	Err  error
}

// BulkProductStateResult counts the medicines changed and names the skipped ones.
type BulkProductStateResult struct {
	Changed int
	Skipped []SkippedProduct
}

// BulkProductStateHandler runs the single deactivate or reactivate over many medicines: each in its own
// transaction, so each change emits its own event.
type BulkProductStateHandler struct {
	deactivate DeactivateProductHandler
	reactivate ReactivateProductHandler
}

// NewBulkProductStateHandler wires the handler.
func NewBulkProductStateHandler(deactivate DeactivateProductHandler, reactivate ReactivateProductHandler) BulkProductStateHandler {
	return BulkProductStateHandler{deactivate: deactivate, reactivate: reactivate}
}

// Handle changes each medicine; one already in that state, or not in the company, is skipped, and so is one
// whose change failed: the medicines already changed stay changed and are always answered.
func (h BulkProductStateHandler) Handle(ctx context.Context, cmd BulkProductStateCommand) (BulkProductStateResult, error) {
	var out BulkProductStateResult
	if len(cmd.ProductIDs) > MaxBulkProducts {
		return out, ErrBulkTooManyProducts
	}
	if cmd.TenantID.IsZero() {
		return out, errors.New("bulk_product_state: tenant id required")
	}
	change := h.deactivate.change
	if cmd.Active {
		change = h.reactivate.change
	}
	for _, id := range cmd.ProductIDs {
		changed, err := change(ctx, ChangeProductStatusCommand{TenantID: cmd.TenantID, ProductID: id, ActorMembershipID: cmd.ActorMembershipID})
		switch {
		case errors.Is(err, product.ErrNotFound):
			out.Skipped = append(out.Skipped, SkippedProduct{ID: id, Code: SkipProductNotFound})
		case err != nil:
			out.Skipped = append(out.Skipped, SkippedProduct{ID: id, Code: SkipProductFailed, Err: err})
		case !changed:
			out.Skipped = append(out.Skipped, SkippedProduct{ID: id, Code: SkipProductUnchanged})
		default:
			out.Changed++
		}
	}
	return out, nil
}
