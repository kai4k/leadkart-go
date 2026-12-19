package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// CorrectProductCommand changes a product's HSN code, pack size and dosage form typed wrong.
type CorrectProductCommand struct {
	TenantID          tenant.ID
	ProductID         product.ID
	ActorMembershipID membership.ID
	Correction        product.Correction
	Reason            string
}

// CorrectProductHandler applies a [product.Correction] under the repository's tx.
type CorrectProductHandler struct {
	products product.Repository
	now      func() time.Time
}

// NewCorrectProductHandler wires the handler.
func NewCorrectProductHandler(products product.Repository, now func() time.Time) CorrectProductHandler {
	if products == nil {
		panic("command: NewCorrectProductHandler products required")
	}
	if now == nil {
		panic("command: NewCorrectProductHandler now required")
	}
	return CorrectProductHandler{products: products, now: now}
}

// Handle corrects the product: [product.ErrNotFound], [product.ErrNothingToCorrect] or
// [product.ErrInvalid].
func (h CorrectProductHandler) Handle(ctx context.Context, cmd CorrectProductCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("correct_product: tenant id required")
	}
	now := h.now()
	err := h.products.UpdateByID(ctx, cmd.TenantID, cmd.ProductID, func(p *product.Product) (bool, error) {
		if err := p.Correct(cmd.ActorMembershipID, cmd.Correction, cmd.Reason, now); err != nil {
			return false, err
		}
		return true, nil
	})
	if err != nil {
		return fmt.Errorf("correct product: %w", err)
	}
	return nil
}
