package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// requireTenant refuses a command that carries no company: every write is scoped by an explicit tenant (ADR 0062).
func requireTenant(op string, id tenancy.ID) error {
	if id.IsZero() {
		return fmt.Errorf("%s: tenant id required", op)
	}
	return nil
}

// ----- create ---------------------------------------------------------------

// CreateSupplierCommand is the input of POST /purchase/suppliers.
type CreateSupplierCommand struct {
	TenantID tenancy.ID
	Actor    memberid.ID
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

// NewCreateSupplierHandler wires the handler; newID is required, now is required.
func NewCreateSupplierHandler(suppliers supplier.Repository, now func() time.Time, newID func() supplier.ID) CreateSupplierHandler {
	if newID == nil {
		panic("command: NewCreateSupplierHandler newID required")
	}
	if now == nil {
		panic("purchase: now is required")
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
	if err := refuseTakenGSTIN(ctx, h.suppliers, s); err != nil {
		return CreateSupplierResult{}, err
	}
	if err := h.suppliers.Add(ctx, s); err != nil {
		return CreateSupplierResult{}, err
	}
	return CreateSupplierResult{SupplierID: s.ID()}, nil
}

// refuseTakenGSTIN is the rule "one live supplier per GSTIN" ([supplier.GSTINClashes], the rule an import
// judges its rows by) for a supplier about to be live: [supplier.ErrGSTINTaken] when another live supplier
// of the company holds its GSTIN. The unique index stays the backstop for two writes racing.
func refuseTakenGSTIN(ctx context.Context, suppliers supplier.Repository, s *supplier.Supplier) error {
	g := s.Details().GSTIN
	if g == "" || !s.IsActive() {
		return nil
	}
	live, err := suppliers.ListLiveGSTINs(ctx, s.TenantID(), []string{g})
	if err != nil {
		return fmt.Errorf("supplier live gstins: %w", err)
	}
	if id, ok := live[g]; ok && id == s.ID() { // the supplier itself is not its own clash
		delete(live, g)
	}
	if _, clash := supplier.GSTINClashes([]supplier.Draft{{GSTIN: g, Active: true}}, live)[0]; clash {
		return supplier.ErrGSTINTaken
	}
	return nil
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
	TenantID   tenancy.ID
	SupplierID supplier.ID
	Change     SupplierChange
	// Edit applies the fields the caller sent to the stored details, for [SupplierUpdate]; ignored otherwise.
	Edit func(supplier.Details) supplier.Details
}

// ChangeSupplierResult is empty: the answer is the resource, read by the caller (ADR 0074).
type ChangeSupplierResult struct{}

// ChangeSupplierHandler updates, deactivates or reactivates a supplier.
type ChangeSupplierHandler struct {
	suppliers supplier.Repository
	now       func() time.Time
}

// NewChangeSupplierHandler wires the handler; now is required.
func NewChangeSupplierHandler(suppliers supplier.Repository, now func() time.Time) ChangeSupplierHandler {
	if now == nil {
		panic("purchase: now is required")
	}
	return ChangeSupplierHandler{suppliers: suppliers, now: now}
}

// Handle applies the change under the supplier's row lock.
func (h ChangeSupplierHandler) Handle(ctx context.Context, cmd ChangeSupplierCommand) (ChangeSupplierResult, error) {
	if err := requireTenant("change supplier", cmd.TenantID); err != nil {
		return ChangeSupplierResult{}, err
	}
	live, err := h.liveGSTINs(ctx, cmd)
	if err != nil {
		return ChangeSupplierResult{}, err
	}
	now := h.now()
	err = h.suppliers.UpdateByID(ctx, cmd.TenantID, cmd.SupplierID, func(s *supplier.Supplier) (bool, error) {
		var merr error
		switch cmd.Change {
		case SupplierUpdate:
			merr = s.Update(cmd.Edit(s.Details()), now)
		case SupplierDeactivate:
			merr = s.Deactivate(now)
		case SupplierReactivate:
			merr = s.Reactivate(now)
		default:
			merr = errors.New("change supplier: unknown change")
		}
		if merr == nil && cmd.Change != SupplierDeactivate {
			merr = gstinClash(s, live)
		}
		return merr == nil, merr
	})
	return ChangeSupplierResult{}, err
}

// liveGSTINs reads, before the supplier's row is locked, the live supplier that holds the GSTIN this change
// would leave on the supplier ([supplier.GSTINClashes]'s input); the closure under the lock only judges. nil
// for a change that leaves no GSTIN to judge. The unique index stays the backstop for a race.
func (h ChangeSupplierHandler) liveGSTINs(ctx context.Context, cmd ChangeSupplierCommand) (map[string]supplier.ID, error) {
	var g string
	if cmd.Change != SupplierDeactivate {
		s, err := h.suppliers.GetByID(ctx, cmd.TenantID, cmd.SupplierID)
		if err != nil {
			return nil, err
		}
		d := s.Details()
		if cmd.Change == SupplierUpdate {
			d = cmd.Edit(d)
		}
		g = supplier.NormaliseGSTIN(d.GSTIN)
	}
	if g == "" {
		return map[string]supplier.ID{}, nil
	}
	live, err := h.suppliers.ListLiveGSTINs(ctx, cmd.TenantID, []string{g})
	if err != nil {
		return nil, fmt.Errorf("supplier live gstins: %w", err)
	}
	return live, nil
}

// gstinClash is the pure judgement under the lock: [supplier.ErrGSTINTaken] when another supplier of live
// holds the GSTIN s now carries as an active supplier (s itself is not its own clash).
func gstinClash(s *supplier.Supplier, live map[string]supplier.ID) error {
	others := make(map[string]supplier.ID, len(live))
	for g, id := range live {
		if id != s.ID() {
			others[g] = id
		}
	}
	d := []supplier.Draft{{GSTIN: s.Details().GSTIN, Active: s.IsActive()}}
	if _, clash := supplier.GSTINClashes(d, others)[0]; clash {
		return supplier.ErrGSTINTaken
	}
	return nil
}
