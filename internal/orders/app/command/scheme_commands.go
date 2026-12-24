package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/scheme"
)

// ErrSchemeProductUnknown refuses a scheme on a product the company's catalogue does not have.
var ErrSchemeProductUnknown = errors.New("orders: scheme: unknown product")

// CreateSchemeCommand makes a free quantity scheme. Terms.SKU and Terms.ProductName are read from the
// catalogue, not taken from the caller; the caller checked that the customers are theirs to name.
type CreateSchemeCommand struct {
	TenantID tenancy.ID
	Terms    scheme.Terms
	By       memberid.ID
}

// CreateSchemeHandler creates the scheme.
type CreateSchemeHandler struct {
	schemes scheme.Repository
	catalog CatalogReader
	now     func() time.Time
	newID   func() scheme.ID
}

// NewCreateSchemeHandler wires the handler.
func NewCreateSchemeHandler(schemes scheme.Repository, catalog CatalogReader, now func() time.Time, newID func() scheme.ID) CreateSchemeHandler {
	if schemes == nil || catalog == nil || now == nil || newID == nil {
		panic("command: NewCreateSchemeHandler schemes, catalog, clock and newID required")
	}
	return CreateSchemeHandler{schemes: schemes, catalog: catalog, now: now, newID: newID}
}

// Handle creates the scheme, returning its id.
func (h CreateSchemeHandler) Handle(ctx context.Context, cmd CreateSchemeCommand) (scheme.ID, error) {
	prices, err := h.catalog.CatalogPrices(ctx, cmd.TenantID, []string{cmd.Terms.ProductID})
	if err != nil {
		return "", fmt.Errorf("orders create_scheme: read product: %w", err)
	}
	product, ok := prices[cmd.Terms.ProductID]
	if !ok {
		return "", ErrSchemeProductUnknown
	}
	cmd.Terms.SKU, cmd.Terms.ProductName = product.SKU, product.Name
	s, err := scheme.New(h.newID(), cmd.TenantID, cmd.Terms, cmd.By, h.now().UTC())
	if err != nil {
		return "", fmt.Errorf("orders create_scheme: %w", err)
	}
	if err := h.schemes.Add(ctx, s); err != nil {
		return "", fmt.Errorf("orders create_scheme: %w", err)
	}
	return s.ID(), nil
}

// UpdateSchemeCommand edits a scheme's name, end date and customers.
type UpdateSchemeCommand struct {
	TenantID        tenancy.ID
	SchemeID        scheme.ID
	Change          scheme.Change
	ExpectedVersion int64
	By              memberid.ID
}

// UpdateSchemeHandler edits the scheme.
type UpdateSchemeHandler struct {
	schemes scheme.Repository
	now     func() time.Time
}

// NewUpdateSchemeHandler wires the handler.
func NewUpdateSchemeHandler(schemes scheme.Repository, now func() time.Time) UpdateSchemeHandler {
	if schemes == nil || now == nil {
		panic("command: NewUpdateSchemeHandler schemes and clock required")
	}
	return UpdateSchemeHandler{schemes: schemes, now: now}
}

// Handle edits the scheme.
func (h UpdateSchemeHandler) Handle(ctx context.Context, cmd UpdateSchemeCommand) error {
	err := h.schemes.UpdateByID(ctx, cmd.TenantID, cmd.SchemeID, func(s *scheme.Scheme) (bool, error) {
		if err := s.Change(cmd.Change, cmd.ExpectedVersion, cmd.By, h.now().UTC()); err != nil {
			return false, err
		}
		return true, nil
	})
	if err != nil {
		return fmt.Errorf("orders update_scheme: %w", err)
	}
	return nil
}

// SetSchemeActiveCommand activates or deactivates a scheme.
type SetSchemeActiveCommand struct {
	TenantID tenancy.ID
	SchemeID scheme.ID
	Active   bool
	By       memberid.ID
}

// SetSchemeActiveHandler activates and deactivates schemes.
type SetSchemeActiveHandler struct {
	schemes scheme.Repository
	now     func() time.Time
}

// NewSetSchemeActiveHandler wires the handler.
func NewSetSchemeActiveHandler(schemes scheme.Repository, now func() time.Time) SetSchemeActiveHandler {
	if schemes == nil || now == nil {
		panic("command: NewSetSchemeActiveHandler schemes and clock required")
	}
	return SetSchemeActiveHandler{schemes: schemes, now: now}
}

// Handle sets the scheme's state; setting the state it has is a no-op.
func (h SetSchemeActiveHandler) Handle(ctx context.Context, cmd SetSchemeActiveCommand) error {
	err := h.schemes.UpdateByID(ctx, cmd.TenantID, cmd.SchemeID, func(s *scheme.Scheme) (bool, error) {
		if cmd.Active {
			return s.Activate(cmd.By, h.now().UTC()), nil
		}
		return s.Deactivate(cmd.By, h.now().UTC()), nil
	})
	if err != nil {
		return fmt.Errorf("orders set_scheme_active: %w", err)
	}
	return nil
}
