package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// AddDrugLicenceCommand records one of a company's drug licences.
type AddDrugLicenceCommand struct {
	TenantID tenant.ID
	Fields   companylicence.Fields
	By       companylicence.Author
}

// AddDrugLicenceHandler records a licence.
type AddDrugLicenceHandler struct {
	licences companylicence.Repository
	now      func() time.Time
	newID    func() companylicence.ID
}

// NewAddDrugLicenceHandler wires the handler.
func NewAddDrugLicenceHandler(licences companylicence.Repository, newID func() companylicence.ID, now func() time.Time) AddDrugLicenceHandler {
	if licences == nil || newID == nil || now == nil {
		panic("command: NewAddDrugLicenceHandler licences, newID and now required")
	}
	return AddDrugLicenceHandler{licences: licences, newID: newID, now: now}
}

// Handle records the licence and returns its id.
func (h AddDrugLicenceHandler) Handle(ctx context.Context, cmd AddDrugLicenceCommand) (companylicence.ID, error) {
	l, err := companylicence.New(h.newID(), cmd.TenantID, cmd.Fields, cmd.By, h.now())
	if err != nil {
		return "", fmt.Errorf("add_drug_licence: %w", err)
	}
	if err := h.licences.Add(ctx, l); err != nil {
		return "", fmt.Errorf("add_drug_licence: %w", err)
	}
	return l.ID(), nil
}

// EditDrugLicenceCommand replaces what a licence states.
type EditDrugLicenceCommand struct {
	TenantID        tenant.ID
	LicenceID       companylicence.ID
	ExpectedVersion int64
	Fields          companylicence.Fields
}

// EditDrugLicenceHandler edits a licence.
type EditDrugLicenceHandler struct {
	licences companylicence.Repository
	now      func() time.Time
}

// NewEditDrugLicenceHandler wires the handler.
func NewEditDrugLicenceHandler(licences companylicence.Repository, now func() time.Time) EditDrugLicenceHandler {
	if licences == nil || now == nil {
		panic("command: NewEditDrugLicenceHandler licences and now required")
	}
	return EditDrugLicenceHandler{licences: licences, now: now}
}

// Handle applies the edit against the version the caller read.
func (h EditDrugLicenceHandler) Handle(ctx context.Context, cmd EditDrugLicenceCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("edit_drug_licence: tenant id required")
	}
	now := h.now()
	err := h.licences.UpdateByID(ctx, cmd.TenantID, cmd.LicenceID, func(l *companylicence.Licence) (bool, error) {
		if err := l.ExpectVersion(cmd.ExpectedVersion); err != nil {
			return false, err
		}
		if err := l.Edit(cmd.Fields, now); err != nil {
			return false, err
		}
		return true, nil
	})
	if err != nil {
		return fmt.Errorf("edit_drug_licence: %w", err)
	}
	return nil
}

// SetDrugLicenceActiveCommand puts a licence in or out of use.
type SetDrugLicenceActiveCommand struct {
	TenantID  tenant.ID
	LicenceID companylicence.ID
	Active    bool
}

// SetDrugLicenceActiveHandler activates and deactivates licences.
type SetDrugLicenceActiveHandler struct {
	licences companylicence.Repository
	now      func() time.Time
}

// NewSetDrugLicenceActiveHandler wires the handler.
func NewSetDrugLicenceActiveHandler(licences companylicence.Repository, now func() time.Time) SetDrugLicenceActiveHandler {
	if licences == nil || now == nil {
		panic("command: NewSetDrugLicenceActiveHandler licences and now required")
	}
	return SetDrugLicenceActiveHandler{licences: licences, now: now}
}

// Handle changes the licence's state; one already there is left as it is.
func (h SetDrugLicenceActiveHandler) Handle(ctx context.Context, cmd SetDrugLicenceActiveCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("set_drug_licence_active: tenant id required")
	}
	now := h.now()
	err := h.licences.UpdateByID(ctx, cmd.TenantID, cmd.LicenceID, func(l *companylicence.Licence) (bool, error) {
		if cmd.Active {
			return l.Activate(now), nil
		}
		return l.Deactivate(now), nil
	})
	if err != nil {
		return fmt.Errorf("set_drug_licence_active: %w", err)
	}
	return nil
}
