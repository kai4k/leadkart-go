package command_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier/suppliertest"
)

// lockAware is a supplier repository that fails any read made while an UpdateByID is in flight: under the
// real adapter that read takes a second pooled connection while the first holds the row lock.
type lockAware struct {
	*suppliertest.FakeRepository
	inFlight bool
	readInTx bool
}

func (r *lockAware) UpdateByID(ctx context.Context, tid tenancy.ID, id supplier.ID, fn func(*supplier.Supplier) (bool, error)) error {
	r.inFlight = true
	defer func() { r.inFlight = false }()
	return r.FakeRepository.UpdateByID(ctx, tid, id, fn)
}

func (r *lockAware) ListLiveGSTINs(ctx context.Context, tid tenancy.ID, g []string) (map[string]supplier.ID, error) {
	r.readInTx = r.readInTx || r.inFlight
	return r.FakeRepository.ListLiveGSTINs(ctx, tid, g)
}

func (r *lockAware) GetByID(ctx context.Context, tid tenancy.ID, id supplier.ID) (*supplier.Supplier, error) {
	r.readInTx = r.readInTx || r.inFlight
	return r.FakeRepository.GetByID(ctx, tid, id)
}

// A supplier change reads the live GSTINs before it locks the supplier; under the lock it only judges.
func TestChangeSupplier_ReadsTheLiveGSTINsBeforeTheLock(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	old := w.manufacturer(takenGSTIN)
	repo := &lockAware{FakeRepository: w.suppliers}
	h := command.NewChangeSupplierHandler(repo, clock)
	ctx := t.Context()

	_, err := h.Handle(ctx, command.ChangeSupplierCommand{TenantID: w.tenantID, SupplierID: old, Change: command.SupplierDeactivate})
	require.NoError(t, err)
	w.manufacturer(takenGSTIN)
	_, err = h.Handle(ctx, command.ChangeSupplierCommand{TenantID: w.tenantID, SupplierID: old, Change: command.SupplierReactivate})
	require.ErrorIs(t, err, supplier.ErrGSTINTaken)

	other := w.manufacturer(validGSTIN27)
	_, err = h.Handle(ctx, command.ChangeSupplierCommand{TenantID: w.tenantID, SupplierID: other, Change: command.SupplierUpdate,
		Edit: func(supplier.Details) supplier.Details {
			return supplier.Details{Name: "Sun Remedies", Kind: supplier.KindManufacturer, GSTIN: " " + takenGSTIN + " ", PaymentTermsDays: 30,
				DrugLicence: "KA-W-22B-12345", MfgLicence: "MFG/KA/123"}
		}})
	require.ErrorIs(t, err, supplier.ErrGSTINTaken, "the candidate GSTIN is judged as the aggregate would keep it")
	require.False(t, repo.readInTx, "no read of the live GSTINs while the supplier's row is locked")
}

// A supplier is not its own clash: keeping its GSTIN on an update is fine.
func TestChangeSupplier_UpdateKeepingItsOwnGSTINIsNotAClash(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	id := w.manufacturer(takenGSTIN)
	_, err := command.NewChangeSupplierHandler(w.suppliers, clock).Handle(t.Context(), command.ChangeSupplierCommand{
		TenantID: w.tenantID, SupplierID: id, Change: command.SupplierUpdate,
		Edit: func(supplier.Details) supplier.Details {
			return supplier.Details{Name: "Renamed", Kind: supplier.KindManufacturer, GSTIN: takenGSTIN, PaymentTermsDays: 30,
				DrugLicence: "KA-W-22B-12345", MfgLicence: "MFG/KA/123"}
		}})
	require.NoError(t, err)
}

// A PATCH is merged onto the row as locked, not onto a copy the caller read earlier.
func TestChangeSupplier_UpdateEditsTheStoredDetails(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	id := w.manufacturer(takenGSTIN)
	h := command.NewChangeSupplierHandler(w.suppliers, clock)
	for _, edit := range []func(*supplier.Details){
		func(d *supplier.Details) { d.Phone = "9876500000" },
		func(d *supplier.Details) { d.Address = "Peenya" },
	} {
		_, err := h.Handle(t.Context(), command.ChangeSupplierCommand{TenantID: w.tenantID, SupplierID: id, Change: command.SupplierUpdate,
			Edit: func(d supplier.Details) supplier.Details { edit(&d); return d }})
		require.NoError(t, err)
	}
	got, err := w.suppliers.GetByID(t.Context(), w.tenantID, id)
	require.NoError(t, err)
	require.Equal(t, "9876500000", got.Details().Phone)
	require.Equal(t, "Peenya", got.Details().Address)
}
