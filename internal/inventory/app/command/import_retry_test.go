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
		return bulkimport.HeldRowView{}, command.ErrInboxRowNotFound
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

func (w productWorld) retry(t *testing.T, row bulkimport.HeldRowView) (command.RetryHeldResult, error) {
	t.Helper()
	return w.h.RetryHeld(t.Context(), command.RetryHeldCommand{TenantID: w.tid, Actor: w.actor, RowID: row.RowID, Version: row.Version,
		CascadeKinds: []bulkimport.Kind{bulkimport.KindProducts, bulkimport.KindBatches}, CommandID: uuid.New()})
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
	require.Equal(t, bulkimport.StateCreated, out.Row.State)
	require.Equal(t, h.ImportID, out.ImportID)
	facts := chunkFacts(t, w.events.got[0])
	require.True(t, facts.Retry)
	require.Equal(t, h.ImportID, facts.ImportID)
	require.Equal(t, []bulkimport.Claim{{SourceKey: "A2", RecordID: out.Row.ID}}, facts.Claims)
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
	keyed := held(t, bulkimport.KindProducts, "A9", productRow("OTHER", "KEY CHANGED"))
	unknownMember := held(t, bulkimport.KindProducts, "A3", map[string]any{"source_key": "A3", "name": "X", "not_a_member": 1})
	badType := held(t, bulkimport.KindProducts, "A4", map[string]any{"source_key": "A4", "name": 7})
	w := retryProductsWorld(t, newFakeHeldRows(good, closed, other, keyed, unknownMember, badType))

	_, err := w.retry(t, bulkimport.HeldRowView{RowID: uuid.New(), Version: 1})
	require.ErrorIs(t, err, command.ErrInboxRowNotFound)
	_, err = w.retry(t, other)
	require.ErrorIs(t, err, command.ErrInboxRowNotFound, "another kind's row is not this kind's")
	_, err = w.retry(t, closed)
	require.ErrorIs(t, err, command.ErrInboxRowClosed)
	stale := good
	stale.Version = 2
	_, err = w.retry(t, stale)
	require.ErrorIs(t, err, command.ErrVersionConflict)

	for name, row := range map[string]bulkimport.HeldRowView{"key": keyed, "member": unknownMember, "type": badType} {
		_, err = w.retry(t, row)
		require.ErrorIs(t, err, command.ErrInboxPayloadInvalid, name)
	}
	var pe *command.PayloadError
	_, err = w.retry(t, keyed)
	require.ErrorAs(t, err, &pe)
	require.Equal(t, bulkimport.FieldSourceKey, pe.Field)
	_, err = w.retry(t, badType)
	require.ErrorAs(t, err, &pe)
	require.Equal(t, "name", pe.Field)
	require.Empty(t, w.products.Products, "no refusal wrote anything")
	require.Empty(t, w.events.got)
}

// Rows the cascade released land as one chunk under the id the release gave, naming their rows.
func TestImportBatches_ReleasedRowsLandAsOneChunk(t *testing.T) {
	t.Parallel()
	w := newBatchWorld(t)
	importID, chunkID := uuid.New(), uuid.New()
	payload := func(r command.ImportBatchRow) json.RawMessage {
		b, err := json.Marshal(r)
		require.NoError(t, err)
		return b
	}
	r1, r2 := uuid.New(), uuid.New()
	res, err := w.h.RetryReleased(t.Context(), command.RetryReleasedCommand{TenantID: w.tid, Actor: w.actor, ImportID: importID, ChunkID: chunkID,
		CascadeKinds: []bulkimport.Kind{bulkimport.KindBatches},
		Rows: []command.ReleasedRow{
			{RowID: r1, Version: 2, Payload: payload(batchRow("B1", "1001", "NB1", printed, stock("3")))},
			{RowID: r2, Version: 5, Payload: payload(batchRow("B2", "STILL-MISSING", "NB2"))},
		}})
	require.NoError(t, err)
	require.Equal(t, []bulkimport.State{bulkimport.StateCreated, bulkimport.StateToFix}, states(res))
	require.Len(t, w.events.got, 1)
	facts := chunkFacts(t, w.events.got[0])
	require.Equal(t, chunkID, facts.ChunkID)
	require.Equal(t, importID, facts.ImportID)
	require.True(t, facts.Retry)
	require.Equal(t, []uuid.UUID{r1, r2}, []uuid.UUID{facts.Retried[0].RowID, facts.Retried[1].RowID})
	require.Equal(t, []int64{2, 5}, []int64{facts.Retried[0].Version, facts.Retried[1].Version})
	require.Equal(t, bulkimport.StateToFix, facts.Retried[1].State)
	require.Len(t, w.movements.Movements, 1, "the opening stock posted once")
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
