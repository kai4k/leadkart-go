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

// ChangeProductStatusCommand moves a product between active and inactive. A product is never
// deleted (ADR 0073): it stays readable and keeps its batches and stock; an inactive product
// takes no new batch.
//
// TenantID is the caller's tenant scope, explicit per ADR 0062.
type ChangeProductStatusCommand struct {
	TenantID          tenant.ID
	ProductID         product.ID
	ActorMembershipID membership.ID
}

// DeactivateProductHandler makes a product inactive. Idempotent: an inactive product is a no-op
// (no event). The existing orders, batches and stock are untouched.
type DeactivateProductHandler struct {
	products product.Repository
	now      func() time.Time
}

// NewDeactivateProductHandler wires the handler. now is the injected clock.
func NewDeactivateProductHandler(products product.Repository, now func() time.Time) DeactivateProductHandler {
	if now == nil {
		panic("command: NewDeactivateProductHandler now required")
	}
	return DeactivateProductHandler{products: products, now: now}
}

// Handle runs the transition on the product aggregate: product.ErrNotFound for a missing product.
func (h DeactivateProductHandler) Handle(ctx context.Context, cmd ChangeProductStatusCommand) error {
	_, err := h.change(ctx, cmd)
	return err
}

// change is Handle, also reporting whether the product moved: the bulk handler counts it.
func (h DeactivateProductHandler) change(ctx context.Context, cmd ChangeProductStatusCommand) (changed bool, err error) {
	if cmd.TenantID.IsZero() {
		return false, errors.New("deactivate_product: tenant id required")
	}
	now := h.now()
	if err := h.products.UpdateByID(ctx, cmd.TenantID, cmd.ProductID, func(p *product.Product) (bool, error) {
		wasActive := p.IsActive()
		if err := p.Deactivate(cmd.ActorMembershipID, now); err != nil {
			return false, err
		}
		changed = p.IsActive() != wasActive
		return changed, nil
	}); err != nil {
		return false, fmt.Errorf("deactivate product: %w", err)
	}
	return changed, nil
}

// ReactivateProductHandler makes an inactive product active again. Idempotent.
type ReactivateProductHandler struct {
	products product.Repository
	now      func() time.Time
}

// NewReactivateProductHandler wires the handler. now is the injected clock.
func NewReactivateProductHandler(products product.Repository, now func() time.Time) ReactivateProductHandler {
	if now == nil {
		panic("command: NewReactivateProductHandler now required")
	}
	return ReactivateProductHandler{products: products, now: now}
}

// Handle runs the transition on the product aggregate: product.ErrNotFound for a missing product.
func (h ReactivateProductHandler) Handle(ctx context.Context, cmd ChangeProductStatusCommand) error {
	_, err := h.change(ctx, cmd)
	return err
}

// change is Handle, also reporting whether the product moved: the bulk handler counts it.
func (h ReactivateProductHandler) change(ctx context.Context, cmd ChangeProductStatusCommand) (changed bool, err error) {
	if cmd.TenantID.IsZero() {
		return false, errors.New("reactivate_product: tenant id required")
	}
	now := h.now()
	if err := h.products.UpdateByID(ctx, cmd.TenantID, cmd.ProductID, func(p *product.Product) (bool, error) {
		wasActive := p.IsActive()
		if err := p.Activate(cmd.ActorMembershipID, now); err != nil {
			return false, err
		}
		changed = p.IsActive() != wasActive
		return changed, nil
	}); err != nil {
		return false, fmt.Errorf("reactivate product: %w", err)
	}
	return changed, nil
}
