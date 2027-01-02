//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:no-synctest — a real Postgres can't be virtualised by synctest.

package adapters_test

import (
	"cmp"
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

func importedSupplier(t *testing.T, tid tenancy.ID, name, gstin string, inactive bool) *supplier.Supplier {
	t.Helper()
	s, err := supplier.NewImported(supplier.NewInput{ID: supplier.ID(ids.NewV7().String()), TenantID: tid, Operator: uuid.New(),
		Details: supplier.Details{Name: name, Kind: supplier.KindPacking, GSTIN: gstin, StateCode: cmp.Or(gstin, "27")[:2]}, Now: supplierImportedAt, Inactive: inactive}, anOrigin())
	require.NoError(t, err)
	return s
}

// A chunk's suppliers go in as one statement: a second supplier of a GSTIN refuses it (and then nothing of
// the chunk is written), and the GSTINs read back by id, an inactive holder's too.
func TestSupplierRepository_AddManyAndTheGSTINHolders(t *testing.T) {
	t.Parallel()
	pool := purchasePool(t)
	repo := adapters.NewSupplierRepository(pool, pg.NewTransactor(pool))
	ctx := t.Context()
	tid := tenancy.ID(ids.NewV7().String())
	const g = "27AAACM1234C1Z5"

	live := importedSupplier(t, tid, "Live Co", g, false)
	asleep := importedSupplier(t, tid, "Asleep Co", "29AAACP1234C1Z5", true)
	require.NoError(t, repo.AddMany(ctx, tid, []*supplier.Supplier{live, asleep}))
	got, err := repo.GetByID(ctx, tid, asleep.ID())
	require.NoError(t, err)
	require.False(t, got.IsActive())
	require.Equal(t, asleep.OperatorPersonID(), got.OperatorPersonID())
	require.Equal(t, "AAACP1234C", got.Details().PAN)

	byGSTIN, err := repo.ListGSTINHolders(ctx, tid, []string{g, "29AAACP1234C1Z5"})
	require.NoError(t, err)
	require.Equal(t, map[string]supplier.ID{g: live.ID(), "29AAACP1234C1Z5": asleep.ID()}, byGSTIN)
	other, err := repo.ListGSTINHolders(ctx, tenancy.ID(ids.NewV7().String()), []string{g})
	require.NoError(t, err)
	require.Empty(t, other, "another company's suppliers are not this one's")

	fresh := importedSupplier(t, tid, "Fresh Co", "", false)
	twin := importedSupplier(t, tid, "Twin Co", "29AAACP1234C1Z5", false)
	require.ErrorIs(t, repo.AddMany(ctx, tid, []*supplier.Supplier{fresh, twin}), supplier.ErrGSTINTaken)
	_, err = repo.GetByID(ctx, tid, fresh.ID())
	require.ErrorIs(t, err, supplier.ErrNotFound, "one statement: nothing of the chunk is written")
}

type eventSpy struct{ events []integrationevents.Event }

func (e *eventSpy) EnqueueInTx(_ context.Context, evs ...integrationevents.Event) error {
	e.events = append(e.events, evs...)
	return nil
}

// heldRows is the Import inbox's held rows as the retry reads them.
type heldRows map[uuid.UUID]bulkimport.HeldRowView

func (h heldRows) HeldRow(_ context.Context, _ tenancy.ID, id uuid.UUID) (bulkimport.HeldRowView, error) {
	if v, ok := h[id]; ok {
		return v, nil
	}
	return bulkimport.HeldRowView{}, bulkimport.ErrHeldRowNotFound
}

// A retry reads the held row, lands it under the import that held it in its own transaction (the record
// carries the key and the import), holds nothing and says Retry; the same row again is already there.
func TestImportSuppliers_ARetryLandsTheHeldRowUnderItsImport(t *testing.T) {
	t.Parallel()
	pool := purchasePool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewSupplierRepository(pool, tx)
	held, events := heldRows{}, &eventSpy{}
	h := command.NewImportSuppliersHandler(tx, repo, held, events, func() time.Time { return supplierImportedAt },
		func() supplier.ID { return supplier.ID(ids.NewV7().String()) }, uuid.New)
	tid := tenancy.ID(ids.NewV7().String())
	member := memberid.ID(uuid.NewString())
	importID, rowID := uuid.New(), uuid.New()
	held[rowID] = bulkimport.HeldRowView{RowID: rowID, ImportID: importID, Kind: bulkimport.KindSuppliers, SourceKey: "R1", Open: true,
		Version: 2, Payload: []byte(`{"source_key":"R1","name":"Fixed Co","kind":"Packing","state":"27"}`)}
	cmd := command.ImportSuppliersCommand{TenantID: tid, Actor: bulkimport.Actor{MembershipID: uuid.MustParse(string(member))}, CommandID: uuid.New(),
		Retry: &bulkimport.RetryOf{Rows: []bulkimport.RowRef{{RowID: rowID, Version: 2}}, CascadeKinds: []bulkimport.Kind{bulkimport.KindProducts}}}

	res, err := h.Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Equal(t, importID, res.ImportID)
	require.Equal(t, bulkimport.StateCreated, res.Rows[0].State)
	got, err := repo.GetByID(t.Context(), tid, supplier.ID(res.Rows[0].ID))
	require.NoError(t, err)
	require.Equal(t, member, got.CreatedBy())
	require.Equal(t, &bulkimport.Origin{ImportID: importID, SourceKey: "R1"}, got.Origin())

	require.Len(t, events.events, 1)
	ev := events.events[0].(integrationevents.SuppliersImportedV1)
	require.True(t, ev.Retry)
	require.Equal(t, 1, ev.Created)
	require.Zero(t, ev.Failed)
	require.Empty(t, ev.Holds, "a retry holds nothing")
	require.Equal(t, importID, ev.ImportID)
	require.Equal(t, []bulkimport.Claim{{SourceKey: "R1", RecordID: res.Rows[0].ID}}, ev.Claims)
	require.Equal(t, rowID, ev.Retried[0].RowID)

	again, err := h.Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Equal(t, bulkimport.StateAlreadyThere, again.Rows[0].State, "the key is on the record: a redelivery lands nothing twice")
	require.Equal(t, res.Rows[0].ID, again.Rows[0].ID)
}
