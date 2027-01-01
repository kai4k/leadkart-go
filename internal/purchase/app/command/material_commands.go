package command

import (
	"context"
	"errors"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
)

// CreateMaterialCommand is the input of POST /purchase/materials.
type CreateMaterialCommand struct {
	TenantID tenancy.ID
	Actor    memberid.ID
	Details  material.Details
}

// CreateMaterialResult carries the new material's id.
type CreateMaterialResult struct{ MaterialID material.ID }

// CreateMaterialHandler adds a packing material. One aggregate, one write.
type CreateMaterialHandler struct {
	materials material.Repository
	now       func() time.Time
	newID     func() material.ID
}

// NewCreateMaterialHandler wires the handler; newID is required, now is required.
func NewCreateMaterialHandler(materials material.Repository, now func() time.Time, newID func() material.ID) CreateMaterialHandler {
	if newID == nil {
		panic("command: NewCreateMaterialHandler newID required")
	}
	if now == nil {
		panic("purchase: now is required")
	}
	return CreateMaterialHandler{materials: materials, now: now, newID: newID}
}

// Handle creates the material. material.ErrInvalid on a bad input; material.ErrNameTaken on a duplicate name.
func (h CreateMaterialHandler) Handle(ctx context.Context, cmd CreateMaterialCommand) (CreateMaterialResult, error) {
	if err := requireTenant("create material", cmd.TenantID); err != nil {
		return CreateMaterialResult{}, err
	}
	m, err := material.New(material.NewInput{ID: h.newID(), TenantID: cmd.TenantID, Actor: cmd.Actor, Details: cmd.Details, Now: h.now()})
	if err != nil {
		return CreateMaterialResult{}, err
	}
	if err := h.materials.Add(ctx, m); err != nil {
		return CreateMaterialResult{}, err
	}
	return CreateMaterialResult{MaterialID: m.ID()}, nil
}

// MaterialChange is what a material write does to the loaded aggregate.
type MaterialChange string

// The writes on an existing material.
const (
	MaterialUpdate     MaterialChange = "update"
	MaterialDeactivate MaterialChange = "deactivate"
	MaterialReactivate MaterialChange = "reactivate"
	// MaterialAdjust counts stock up or down by hand (an opening balance, a physical count).
	MaterialAdjust MaterialChange = "adjust"
)

// ChangeMaterialCommand is the input of PATCH /materials/{id}, its switch routes and its stock adjustment.
type ChangeMaterialCommand struct {
	TenantID   tenancy.ID
	Actor      memberid.ID
	MaterialID material.ID
	Change     MaterialChange
	// Edit applies the fields the caller sent to the stored details, for [MaterialUpdate].
	Edit func(material.Details) material.Details
	// Delta is the signed quantity of [MaterialAdjust]; Reason names why.
	Delta  int64
	Reason string
}

// ChangeMaterialResult is empty: the answer is the resource, read by the caller (ADR 0074).
type ChangeMaterialResult struct{}

// ChangeMaterialHandler updates, switches or adjusts a packing material.
type ChangeMaterialHandler struct {
	uow           pg.TenantUnitOfWork
	lock          MaterialLocker
	materials     material.Repository
	now           func() time.Time
	newMovementID func() string
}

// NewChangeMaterialHandler wires the handler; newMovementID is required, now is required.
func NewChangeMaterialHandler(uow pg.TenantUnitOfWork, lock MaterialLocker, materials material.Repository, now func() time.Time, newMovementID func() string) ChangeMaterialHandler {
	if uow == nil || lock == nil || newMovementID == nil {
		panic("command: NewChangeMaterialHandler uow, lock and newMovementID required")
	}
	if now == nil {
		panic("purchase: now is required")
	}
	return ChangeMaterialHandler{uow: uow, lock: lock, materials: materials, now: now, newMovementID: newMovementID}
}

// Handle applies the change under the material's row lock; a count correction moves stock, so it takes the company's
// packing-material lock first ([MaterialLocker]).
func (h ChangeMaterialHandler) Handle(ctx context.Context, cmd ChangeMaterialCommand) (ChangeMaterialResult, error) {
	if err := requireTenant("change material", cmd.TenantID); err != nil {
		return ChangeMaterialResult{}, err
	}
	now := h.now()
	change := func(ctx context.Context) error {
		return h.materials.UpdateByID(ctx, cmd.TenantID, cmd.MaterialID, func(m *material.Material) (bool, error) {
			var merr error
			switch cmd.Change {
			case MaterialUpdate:
				merr = m.Update(cmd.Edit(m.Details()), now)
			case MaterialDeactivate:
				merr = m.Deactivate(now)
			case MaterialReactivate:
				merr = m.Reactivate(now)
			case MaterialAdjust:
				merr = m.Apply(material.MovementAdjustment, cmd.Delta, cmd.Reason, cmd.Actor, h.newMovementID(), now)
			default:
				merr = errors.New("change material: unknown change")
			}
			return merr == nil, merr
		})
	}
	if cmd.Change != MaterialAdjust {
		return ChangeMaterialResult{}, change(ctx)
	}
	err := h.uow.WithinTenantTx(ctx, tenancy.ID(cmd.TenantID), func(ctx context.Context) error {
		if err := h.lock.LockMaterials(ctx, cmd.TenantID); err != nil {
			return err
		}
		return change(ctx)
	})
	return ChangeMaterialResult{}, err
}
