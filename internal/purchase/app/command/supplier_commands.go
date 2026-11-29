package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// requireTenant refuses a command that carries no company: every write is scoped by an explicit tenant (ADR 0062).
func requireTenant(op string, id tenant.ID) error {
	if id.IsZero() {
		return fmt.Errorf("%s: tenant id required", op)
	}
	return nil
}

// ----- create ---------------------------------------------------------------

// CreateSupplierCommand is the input of POST /purchase/suppliers.
type CreateSupplierCommand struct {
	TenantID tenant.ID
	Actor    membership.ID
	Details  supplier.Details
}

// CreateSupplierResult carries the new supplier's id.
type CreateSupplierResult struct{ SupplierID supplier.ID }

// CreateSupplierHandler adds a supplier. One aggregate, one write: no unit of work.
type CreateSupplierHandler struct {
	suppliers supplier.Repository
	now       func() time.Time
	newID     func() supplier.ID
}

// NewCreateSupplierHandler wires the handler; newID is required, now nil → time.Now.
func NewCreateSupplierHandler(suppliers supplier.Repository, now func() time.Time, newID func() supplier.ID) CreateSupplierHandler {
	if newID == nil {
		panic("command: NewCreateSupplierHandler newID required")
	}
	if now == nil {
		now = time.Now
	}
	return CreateSupplierHandler{suppliers: suppliers, now: now, newID: newID}
}

// Handle creates the supplier. supplier.ErrInvalid / ErrLicenceRequired on a bad input;
// supplier.ErrGSTINTaken when a live supplier already has the GSTIN.
func (h CreateSupplierHandler) Handle(ctx context.Context, cmd CreateSupplierCommand) (CreateSupplierResult, error) {
	if err := requireTenant("create supplier", cmd.TenantID); err != nil {
		return CreateSupplierResult{}, err
	}
	s, err := supplier.New(supplier.NewInput{ID: h.newID(), TenantID: cmd.TenantID, Actor: cmd.Actor, Details: cmd.Details, Now: h.now()})
	if err != nil {
		return CreateSupplierResult{}, err
	}
	if err := h.suppliers.Add(ctx, s); err != nil {
		return CreateSupplierResult{}, err
	}
	return CreateSupplierResult{SupplierID: s.ID()}, nil
}

// ----- update / status --------------------------------------------------------

// SupplierChange is what a supplier write does to the loaded aggregate.
type SupplierChange string

// The writes on an existing supplier.
const (
	SupplierUpdate     SupplierChange = "update"
	SupplierDeactivate SupplierChange = "deactivate"
	SupplierReactivate SupplierChange = "reactivate"
)

// ChangeSupplierCommand is the input of PATCH /suppliers/{id} and its deactivate / reactivate routes.
type ChangeSupplierCommand struct {
	TenantID   tenant.ID
	SupplierID supplier.ID
	Change     SupplierChange
	// Details is the whole new set for [SupplierUpdate]; ignored otherwise.
	Details supplier.Details
}

// ChangeSupplierResult is empty: the answer is the resource, read by the caller (ADR 0074).
type ChangeSupplierResult struct{}

// ChangeSupplierHandler updates, deactivates or reactivates a supplier.
type ChangeSupplierHandler struct {
	suppliers supplier.Repository
	now       func() time.Time
}

// NewChangeSupplierHandler wires the handler; now nil → time.Now.
func NewChangeSupplierHandler(suppliers supplier.Repository, now func() time.Time) ChangeSupplierHandler {
	if now == nil {
		now = time.Now
	}
	return ChangeSupplierHandler{suppliers: suppliers, now: now}
}

// Handle applies the change under the supplier's row lock.
func (h ChangeSupplierHandler) Handle(ctx context.Context, cmd ChangeSupplierCommand) (ChangeSupplierResult, error) {
	if err := requireTenant("change supplier", cmd.TenantID); err != nil {
		return ChangeSupplierResult{}, err
	}
	now := h.now()
	err := h.suppliers.UpdateByID(ctx, cmd.TenantID, cmd.SupplierID, func(s *supplier.Supplier) (bool, error) {
		var merr error
		switch cmd.Change {
		case SupplierUpdate:
			merr = s.Update(cmd.Details, now)
		case SupplierDeactivate:
			merr = s.Deactivate(now)
		case SupplierReactivate:
			merr = s.Reactivate(now)
		default:
			merr = errors.New("change supplier: unknown change")
		}
		return merr == nil, merr
	})
	return ChangeSupplierResult{}, err
}
