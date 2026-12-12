package command_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

// fakeHeldRows answers the held rows a test puts in it, as the imports query would.
type fakeHeldRows struct {
	rows map[uuid.UUID]bulkimport.HeldRowView
}

func newFakeHeldRows(rows ...bulkimport.HeldRowView) *fakeHeldRows {
	f := &fakeHeldRows{rows: map[uuid.UUID]bulkimport.HeldRowView{}}
	for _, r := range rows {
		f.rows[r.RowID] = r
	}
	return f
}

func (f *fakeHeldRows) HeldRow(_ context.Context, _ tenant.ID, id uuid.UUID) (bulkimport.HeldRowView, error) {
	r, ok := f.rows[id]
	if !ok {
		return bulkimport.HeldRowView{}, bulkimport.ErrHeldRowNotFound
	}
	return r, nil
}

// held is an open held row of kind carrying row as its payload.
func held(t *testing.T, kind bulkimport.Kind, key string, row any) bulkimport.HeldRowView {
	t.Helper()
	payload, err := json.Marshal(row)
	require.NoError(t, err)
	return bulkimport.HeldRowView{RowID: uuid.New(), ImportID: uuid.New(), Kind: kind, SourceKey: key, Payload: payload, Version: 3, Open: true}
}

// retryProductsWorld is a products world whose handler can retry the rows of reader.
func retryProductsWorld(t *testing.T, reader command.HeldRowReader) productWorld {
	t.Helper()
	w := newProductWorld(t, commercepolicy.DrugScheduleOptional)
	pol, _, _ := catalogPolicy(commercepolicy.DrugScheduleOptional)
	w.h = command.NewImportProductsHandler(&fakeUoW{}, w.products, pol, w.suppliers, reader, w.events,
		func() time.Time { return fixedNow }, testNewProductID, uuid.New)
	return w
}

func (w productWorld) retry(t *testing.T, row bulkimport.HeldRowView) (bulkimport.LandingResult, error) {
	t.Helper()
	return w.h.Retry(t.Context(), tenancy.ID(w.tid), w.actor, &bulkimport.RetryOf{
		Rows:         []bulkimport.RowRef{{RowID: row.RowID, Version: row.Version}},
		CascadeKinds: []bulkimport.Kind{bulkimport.KindProducts, bulkimport.KindBatches},
	}, uuid.New())
}

// A record imported before answers already_there from its own key, not from a ledger of the import.
func TestImportProducts_AlreadyThereFromTheRecordsOwnKey(t *testing.T) {
	t.Parallel()
	w := newProductWorld(t, commercepolicy.DrugScheduleOptional)
	earlier := landedProduct(t, w.products, w.tid, "K1")
	res := w.commit(t, productRow("K1", "SAME KEY, ANOTHER NAME"))
	require.Equal(t, []bulkimport.State{bulkimport.StateAlreadyThere}, states(res))
	require.Equal(t, earlier.ID().String(), res.Rows[0].ID)
	require.Len(t, w.products.Products, 1, "nothing new was made")
}

// A batch whose product key has not landed waits for it, holding the row (no record, no stock).
func TestImportBatches_WaitsForAProductKeyNotLanded(t *testing.T) {
	t.Parallel()
	w := newBatchWorld(t)
	res := w.commit(t, batchRow("B1", "NOT-YET", "NB1", printed, stock("4")))
	require.Equal(t, []bulkimport.State{bulkimport.StateToFix}, states(res))
	require.Equal(t, bulkimport.Reason{Code: "waiting_for", Field: "product_key", Ref: &bulkimport.Ref{Kind: bulkimport.KindProducts, SourceKey: "NOT-YET"}}, res.Rows[0].Reasons[0])
	require.Empty(t, w.batches.Batches)
	require.Empty(t, w.movements.Movements)
	require.Equal(t, []string{"B1"}, heldKeys(chunkFacts(t, w.events.got[0])))
}

// A maker key resolves through Purchase's answer for the key, not through a ledger of the import.
func TestImportBatches_ManufacturerByKeyFromPurchase(t *testing.T) {
	t.Parallel()
	medisun := command.SupplierFact{ID: uuid.NewString(), Name: "Medisun Labs", MfgLicence: "ML-77"}
	w := newBatchWorld(t, medisun)
	w.suppliers.keys["S1"] = medisun.ID
	res := w.commit(t, batchRow("B1", "1001", "NB1", printed, batchMaker("", "S1", "")))
	require.Equal(t, medisun.ID, w.stored(t, res.Rows[0].ID).SupplierID())
}

// A chunk's claims, holds, retried rows and cascade kinds all travel on its one chunk event.
func TestImportProducts_HoldsAndClaimsTravelOnTheChunkEvent(t *testing.T) {
	t.Parallel()
	row := productRow("", "NO KEY YET")
	w := retryProductsWorld(t, newFakeHeldRows())
	w.commit(t, productRow("A1", "FIRST", gst("5")), row)
	first := chunkFacts(t, w.events.got[0])
	require.Equal(t, []string{""}, heldKeys(first))
	require.Equal(t, []bulkimport.Claim{{SourceKey: "A1", RecordID: first.Claims[0].RecordID}}, first.Claims)
	require.Empty(t, first.Retried)

	// The retry of a held row: its outcome is a retried row at the version read, the holds are none.
	fixed := productRow("A2", "SECOND", gst("5"))
	h := held(t, bulkimport.KindProducts, "A2", fixed)
	w = retryProductsWorld(t, newFakeHeldRows(h))
	out, err := w.retry(t, h)
	require.NoError(t, err)
	require.Equal(t, []bulkimport.State{bulkimport.StateCreated}, states(out))
	require.Equal(t, h.ImportID, out.ImportID)
	facts := chunkFacts(t, w.events.got[0])
	require.True(t, facts.Retry)
	require.Equal(t, h.ImportID, facts.ImportID)
	require.Equal(t, []bulkimport.Claim{{SourceKey: "A2", RecordID: out.Rows[0].ID}}, facts.Claims)
	require.Empty(t, facts.Holds)
	require.Equal(t, []bulkimport.RetriedRow{{RowID: h.RowID, Version: 3, State: bulkimport.StateCreated}}, facts.Retried)
	require.Equal(t, []bulkimport.Kind{bulkimport.KindProducts, bulkimport.KindBatches}, facts.CascadeKinds)
	ev, ok := w.events.got[0].(integrationevents.ProductsImportedV1)
	require.True(t, ok)
	require.Equal(t, 1, ev.Created)
}

func TestImportProducts_RetryRefusals(t *testing.T) {
	t.Parallel()
	good := held(t, bulkimport.KindProducts, "A2", productRow("A2", "SECOND"))
	closed := good
	closed.RowID, closed.Open = uuid.New(), false
	other := held(t, bulkimport.KindBatches, "B1", batchRow("B1", "1001", "NB1"))
	unknownMember := held(t, bulkimport.KindProducts, "A3", map[string]any{"source_key": "A3", "name": "X", "not_a_member": 1})
	badType := held(t, bulkimport.KindProducts, "A4", map[string]any{"source_key": "A4", "name": 7})
	w := retryProductsWorld(t, newFakeHeldRows(good, closed, other, unknownMember, badType))

	_, err := w.retry(t, bulkimport.HeldRowView{RowID: uuid.New(), Version: 1})
	require.ErrorIs(t, err, bulkimport.ErrHeldRowNotFound)
	_, err = w.retry(t, other)
	require.ErrorIs(t, err, bulkimport.ErrHeldRowNotFound, "another kind's row is not this kind's")
	_, err = w.retry(t, closed)
	require.ErrorIs(t, err, bulkimport.ErrHeldRowClosed)
	stale := good
	stale.Version = 2
	_, err = w.retry(t, stale)
	require.ErrorIs(t, err, bulkimport.ErrHeldRowMoved)

	for name, row := range map[string]bulkimport.HeldRowView{"member": unknownMember, "type": badType} {
		_, err = w.retry(t, row)
		require.ErrorIs(t, err, bulkimport.ErrHeldPayloadInvalid, name)
	}
	var pe *bulkimport.HeldPayloadError
	_, err = w.retry(t, unknownMember)
	require.ErrorAs(t, err, &pe)
	require.Equal(t, "not_a_member", pe.Field)
	require.Equal(t, bulkimport.CodeUnknownField, pe.Code)
	_, err = w.retry(t, badType)
	require.ErrorAs(t, err, &pe)
	require.Equal(t, "name", pe.Field)
	require.Empty(t, w.products.Products, "no refusal wrote anything")
	require.Empty(t, w.events.got)
}

// Rows the cascade released land as one chunk under the id the release gave, naming their rows. Each is
// read again from the inbox; one a person closed or edited since is left there, the rest land.
func TestImportBatches_ReleasedRowsLandAsOneChunk(t *testing.T) {
	t.Parallel()
	importID, chunkID := uuid.New(), uuid.New()
	mk := func(key string, version int64, row command.ImportBatchRow) bulkimport.HeldRowView {
		v := held(t, bulkimport.KindBatches, key, row)
		v.ImportID, v.Version = importID, version
		return v
	}
	r1 := mk("B1", 2, batchRow("B1", "1001", "NB1", printed, stock("3")))
	r2 := mk("B2", 5, batchRow("B2", "STILL-MISSING", "NB2"))
	dismissed := mk("B3", 1, batchRow("B3", "1001", "NB3"))
	dismissed.Open = false
	edited := mk("B4", 7, batchRow("B4", "1001", "NB4"))
	w := newBatchWorld(t)
	w.h = command.NewImportBatchesHandler(&fakeUoW{}, w.batches, w.products, w.movements, batchPolicy(), w.suppliers, newFakeHeldRows(r1, r2, dismissed, edited), w.events,
		func() time.Time { return fixedNow }, testNewBatchID, testNewMovementID, uuid.New)
	ref := func(v bulkimport.HeldRowView, version int64) bulkimport.RowRef {
		return bulkimport.RowRef{RowID: v.RowID, Version: version}
	}
	out, err := w.h.RetryReleased(t.Context(), command.RetryReleasedCommand{TenantID: w.tid, Actor: w.actor, ImportID: importID, ChunkID: chunkID,
		CascadeKinds: []bulkimport.Kind{bulkimport.KindBatches},
		Rows:         []bulkimport.RowRef{ref(r1, 2), ref(r2, 5), ref(dismissed, 1), ref(edited, 6)}})
	require.NoError(t, err)
	require.Equal(t, []bulkimport.State{bulkimport.StateCreated, bulkimport.StateToFix}, states(out.Landed))
	require.Len(t, out.Skipped, 2, "the dismissed row and the edited row stay in the inbox")
	require.ErrorIs(t, out.Skipped[0].Reason, bulkimport.ErrHeldRowClosed)
	require.ErrorIs(t, out.Skipped[1].Reason, bulkimport.ErrHeldRowMoved)
	require.Len(t, w.events.got, 1)
	facts := chunkFacts(t, w.events.got[0])
	require.Equal(t, chunkID, facts.ChunkID)
	require.Equal(t, importID, facts.ImportID)
	require.True(t, facts.Retry)
	require.Equal(t, []uuid.UUID{r1.RowID, r2.RowID}, []uuid.UUID{facts.Retried[0].RowID, facts.Retried[1].RowID})
	require.Equal(t, []int64{2, 5}, []int64{facts.Retried[0].Version, facts.Retried[1].Version})
	require.Equal(t, bulkimport.StateToFix, facts.Retried[1].State)
	require.Len(t, w.movements.Movements, 1, "the opening stock posted once")
}

// A release of a kind outside its cascade lands nothing, and says so before reading a row.
func TestImportBatches_ReleaseOutsideItsCascadeFailsClosed(t *testing.T) {
	t.Parallel()
	w := newBatchWorld(t)
	_, err := w.h.RetryReleased(t.Context(), command.RetryReleasedCommand{TenantID: w.tid, Actor: w.actor, ImportID: uuid.New(), ChunkID: uuid.New(),
		CascadeKinds: []bulkimport.Kind{bulkimport.KindProducts},
		Rows:         []bulkimport.RowRef{{RowID: uuid.New(), Version: 1}}})
	require.ErrorIs(t, err, bulkimport.ErrReleaseOutsideCascade)
	require.Empty(t, w.events.got)
}

// Rows of another import than the release's fail closed: nothing lands.
func TestImportBatches_ReleasedRowsOfAnotherImportFailClosed(t *testing.T) {
	t.Parallel()
	v := held(t, bulkimport.KindBatches, "B1", batchRow("B1", "1001", "NB1"))
	w := newBatchWorld(t)
	w.h = command.NewImportBatchesHandler(&fakeUoW{}, w.batches, w.products, w.movements, batchPolicy(), w.suppliers, newFakeHeldRows(v), w.events,
		func() time.Time { return fixedNow }, testNewBatchID, testNewMovementID, uuid.New)
	_, err := w.h.RetryReleased(t.Context(), command.RetryReleasedCommand{TenantID: w.tid, Actor: w.actor, ImportID: uuid.New(), ChunkID: uuid.New(),
		CascadeKinds: []bulkimport.Kind{bulkimport.KindBatches},
		Rows:         []bulkimport.RowRef{{RowID: v.RowID, Version: v.Version}}})
	require.ErrorIs(t, err, bulkimport.ErrReleasedRowAbsent)
	require.Empty(t, w.events.got)
}

func TestNewImportProductsHandler_PanicsOnNilNow(t *testing.T) {
	t.Parallel()
	w := newProductWorld(t, commercepolicy.DrugScheduleOptional)
	pol, _, _ := catalogPolicy(commercepolicy.DrugScheduleOptional)
	require.Panics(t, func() {
		command.NewImportProductsHandler(&fakeUoW{}, w.products, pol, w.suppliers, newFakeHeldRows(), w.events, nil, testNewProductID, uuid.New)
	})
}

func TestNewImportBatchesHandler_PanicsOnNilNow(t *testing.T) {
	t.Parallel()
	w := newBatchWorld(t)
	pol, _, _ := catalogPolicy(commercepolicy.DrugScheduleOptional)
	require.Panics(t, func() {
		command.NewImportBatchesHandler(&fakeUoW{}, w.batches, w.products, w.movements, pol, w.suppliers, newFakeHeldRows(), w.events,
			nil, testNewBatchID, testNewMovementID, uuid.New)
	})
}

func batchPolicy() command.PolicyReader {
	pol, _, _ := catalogPolicy(commercepolicy.DrugScheduleOptional)
	return pol
}
