//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; each case is a handful of short
// tenant-scoped statements on a fresh tenant.

package adapters_test

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

// importedProductKeyed is an imported product landed from the given import and source key.
func (r *stockRig) importedProductKeyed(t *testing.T, o bulkimport.Origin) *product.Product {
	t.Helper()
	p, err := product.NewImported(product.ID(ids.NewV7().String()), r.tid, r.actor, uuid.Nil, o,
		product.ImportSpec{SKU: "K-" + ids.NewV7().String()[24:], Name: "Keyed"}, fixedNow)
	require.NoError(t, err)
	return p
}

// A source key names one product of the company: a second product from the same key is
// ErrSourceKeyTaken (the import's commit makes it a conflict), another company's key is its own, and
// the key read answers the record with the import that landed it.
func TestProductRepository_SourceKeyIsUnique(t *testing.T) {
	rig := newStockRig(t)
	o := bulkimport.Origin{ImportID: uuid.New(), SourceKey: "row-7"}
	first := rig.importedProductKeyed(t, o)
	require.NoError(t, rig.products.AddMany(rig.ctx, rig.tid, []*product.Product{first}))

	twin := rig.importedProductKeyed(t, bulkimport.Origin{ImportID: uuid.New(), SourceKey: "row-7"})
	require.ErrorIs(t, rig.products.AddMany(rig.ctx, rig.tid, []*product.Product{twin}), product.ErrSourceKeyTaken)
	require.ErrorIs(t, rig.products.Add(rig.ctx, twin), product.ErrSourceKeyTaken)

	other := newStockRig(t)
	foreign := other.importedProductKeyed(t, o)
	require.NoError(t, other.products.AddMany(other.ctx, other.tid, []*product.Product{foreign}), "keys are per company")

	got, err := rig.products.ListIDsBySourceKeys(rig.ctx, rig.tid, []string{"row-7", "row-8"})
	require.NoError(t, err)
	require.Equal(t, map[string]product.Keyed{"row-7": {ID: first.ID(), ImportID: o.ImportID}}, got)

	back, err := rig.products.GetByID(rig.ctx, rig.tid, first.ID())
	require.NoError(t, err)
	gotOrigin, ok := back.Origin()
	require.True(t, ok)
	require.Equal(t, o, gotOrigin, "the record carries its own provenance")
}

func TestBatchRepository_SourceKeyIsUnique(t *testing.T) {
	rig := newStockRig(t)
	pid := rig.product(t, product.Spec{DosageForm: "Tablet"})
	o := bulkimport.Origin{ImportID: uuid.New(), SourceKey: "lot-1"}
	build := func(number string, o bulkimport.Origin) *batch.Batch {
		t.Helper()
		b, err := batch.NewImported(batch.ID(ids.NewV7().String()), pid, rig.tid, rig.actor, uuid.Nil, o, batch.ImportSpec{BatchNumber: number}, fixedNow)
		require.NoError(t, err)
		return b
	}
	first := build("B-1", o)
	require.NoError(t, rig.batches.AddMany(rig.ctx, rig.tid, []*batch.Batch{first}))

	twin := build("B-2", bulkimport.Origin{ImportID: uuid.New(), SourceKey: "lot-1"})
	require.ErrorIs(t, rig.batches.AddMany(rig.ctx, rig.tid, []*batch.Batch{twin}), batch.ErrSourceKeyTaken)
	require.ErrorIs(t, rig.batches.Add(rig.ctx, twin), batch.ErrSourceKeyTaken)

	got, err := rig.batches.ListIDsBySourceKeys(rig.ctx, rig.tid, []string{"lot-1", "lot-2"})
	require.NoError(t, err)
	require.Equal(t, map[string]batch.Keyed{"lot-1": {ID: first.ID(), ImportID: o.ImportID}}, got)

	back, err := rig.batches.GetByID(rig.ctx, rig.tid, first.ID())
	require.NoError(t, err)
	gotOrigin, ok := back.Origin()
	require.True(t, ok)
	require.Equal(t, o, gotOrigin)
}

// A chunk of imported products is one Registered event, written with the rows: never one per product.
func TestProductRepository_AddManyDrainsOneRegisteredEvent(t *testing.T) {
	// arch-test:no-parallel — cross-tenant scan; uses TruncateAll
	sharedPG.TruncateAll(t)
	rig := newStockRig(t)
	imp := uuid.New()
	ps := make([]*product.Product, 3)
	for i := range ps {
		ps[i] = rig.importedProductKeyed(t, bulkimport.Origin{ImportID: imp, SourceKey: "row-" + string(rune('a'+i))})
	}
	require.NoError(t, rig.products.AddMany(rig.ctx, rig.tid, ps))

	rows := messagingtest.RowsForTopic(messagingtest.DrainOutbox(t.Context(), t, repoFixture(t)), integrationevents.Topic)
	require.Len(t, rows, 1)
	var got integrationevents.ProductsRegisteredV1
	require.NoError(t, json.Unmarshal(rows[0].Message.Payload, &got))
	require.Equal(t, "import", got.Source)
	require.Equal(t, imp, got.ImportID)
	require.Len(t, got.Items, 3)
	for i, p := range ps {
		require.Equal(t, p.ID().String(), got.Items[i].ProductID.String(), "items keep the chunk's row order")
	}
}

// A chunk of imported batches is one Registered event carrying each batch's opening stock.
func TestBatchRepository_AddManyDrainsOneRegisteredEventWithOpeningStock(t *testing.T) {
	// arch-test:no-parallel — cross-tenant scan; uses TruncateAll
	sharedPG.TruncateAll(t)
	rig := newStockRig(t)
	pid := rig.product(t, product.Spec{DosageForm: "Tablet"})
	messagingtest.DrainOutbox(t.Context(), t, repoFixture(t)) // the product's own event
	imp := uuid.New()
	mk := func(number string, key string, stock int64) *batch.Batch {
		t.Helper()
		b, err := batch.NewImported(batch.ID(ids.NewV7().String()), pid, rig.tid, rig.actor, uuid.Nil,
			bulkimport.Origin{ImportID: imp, SourceKey: key}, batch.ImportSpec{BatchNumber: number}, fixedNow)
		require.NoError(t, err)
		if stock > 0 {
			require.NoError(t, b.ApplyMovement(batch.MovementInbound, stock, fixedNow, fixedNow))
		}
		return b
	}
	require.NoError(t, rig.batches.AddMany(rig.ctx, rig.tid, []*batch.Batch{mk("B-1", "k1", 12), mk("B-2", "k2", 0)}))

	rows := messagingtest.RowsForTopic(messagingtest.DrainOutbox(t.Context(), t, repoFixture(t)), integrationevents.Topic)
	var registered []integrationevents.BatchesRegisteredV1
	for _, row := range rows {
		if row.Message.Metadata.Get(messaging.HeaderEventType) != (integrationevents.BatchesRegisteredV1{}).Topic() {
			continue
		}
		var e integrationevents.BatchesRegisteredV1
		require.NoError(t, json.Unmarshal(row.Message.Payload, &e))
		registered = append(registered, e)
	}
	require.Len(t, registered, 1)
	require.Equal(t, []int64{12, 0}, []int64{registered[0].Items[0].OpeningQty, registered[0].Items[1].OpeningQty})
}
