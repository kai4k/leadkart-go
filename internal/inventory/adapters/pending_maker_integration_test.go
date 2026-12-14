//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; each case is a handful of short
// tenant-scoped statements on a fresh tenant.
//
// arch-test:no-synctest — the concurrency test parks a transaction on a channel against a real Postgres row lock; synctest cannot virtualise the wire.

package adapters_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// A product an import landed without its maker keeps the supplier key it waits on; the key read finds
// the company's waiting products only; the link clears the wait in the store, and the stored product
// is then no longer found by it. A hand edit of the maker ends the wait too.
func TestProductRepository_PendingMakerKey_RoundTripsAndRelinks(t *testing.T) {
	rig := newStockRig(t)
	waiting := rig.importedProduct(t, product.ImportSpec{Active: true, PendingMakerKey: "SUP-1"})
	other := rig.importedProduct(t, product.ImportSpec{Active: true, PendingMakerKey: "SUP-2"})
	none := rig.importedProduct(t, product.ImportSpec{Active: true})
	require.NoError(t, rig.products.AddMany(rig.ctx, rig.tid, []*product.Product{waiting, other, none}))
	foreign := newStockRig(t)
	theirs := foreign.importedProduct(t, product.ImportSpec{Active: true, PendingMakerKey: "SUP-1"})
	require.NoError(t, foreign.products.AddMany(foreign.ctx, foreign.tid, []*product.Product{theirs}))

	got, err := rig.products.GetByID(rig.ctx, rig.tid, waiting.ID())
	require.NoError(t, err)
	require.Equal(t, "SUP-1", got.PendingMakerKey())

	byKey, err := rig.products.ListIDsByPendingMakerKeys(rig.ctx, rig.tid, []string{"SUP-1", "NOBODY"})
	require.NoError(t, err)
	require.Equal(t, map[string][]product.ID{"SUP-1": {waiting.ID()}}, byKey, "the company's own waiting products, by key")

	require.NoError(t, rig.products.UpdateByID(rig.ctx, rig.tid, waiting.ID(), func(p *product.Product) (bool, error) {
		return p.LinkMaker("SUP-1", "Acme Labs", rig.actor, fixedNow)
	}))
	got, err = rig.products.GetByID(rig.ctx, rig.tid, waiting.ID())
	require.NoError(t, err)
	require.Equal(t, "Acme Labs", got.Manufacturer())
	require.Empty(t, got.PendingMakerKey())
	byKey, err = rig.products.ListIDsByPendingMakerKeys(rig.ctx, rig.tid, []string{"SUP-1"})
	require.NoError(t, err)
	require.Empty(t, byKey)

	require.NoError(t, rig.products.UpdateByID(rig.ctx, rig.tid, other.ID(), func(p *product.Product) (bool, error) {
		by := "By Hand"
		return true, p.Update(rig.actor, product.UpdateSpec{Manufacturer: &by}, fixedNow)
	}))
	byKey, err = rig.products.ListIDsByPendingMakerKeys(rig.ctx, rig.tid, []string{"SUP-2"})
	require.NoError(t, err)
	require.Empty(t, byKey, "a hand-set maker no longer waits")
}

// The link is audited by the outbox (ADR 0027): the product's own update event, naming the product and
// the manufacturer, is written in the transaction of the link, under the importing member.
func TestProductRepository_LinkMaker_WritesTheProductUpdatedEvent(t *testing.T) {
	// arch-test:no-parallel — drains the shared outbox
	rig := newStockRig(t)
	waiting := rig.importedProduct(t, product.ImportSpec{Active: true, PendingMakerKey: "SUP-AUDIT"})
	require.NoError(t, rig.products.AddMany(rig.ctx, rig.tid, []*product.Product{waiting}))
	require.NoError(t, rig.products.UpdateByID(rig.ctx, rig.tid, waiting.ID(), func(p *product.Product) (bool, error) {
		return p.LinkMaker("SUP-AUDIT", "Acme Labs", rig.actor, fixedNow)
	}))

	var found int
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, repoFixture(t)) {
		if row.Message.Metadata.Get(messaging.HeaderEventType) != "inventory.product_updated.v1" {
			continue
		}
		var payload struct {
			ProductID     string   `json:"product_id"`
			ChangedFields []string `json:"changed_fields"`
		}
		require.NoError(t, json.Unmarshal(row.Message.Payload, &payload))
		if payload.ProductID == waiting.ID().String() {
			found++
			require.Equal(t, []string{"manufacturer"}, payload.ChangedFields)
			require.Equal(t, rig.tid.String(), row.Message.Metadata.Get(messaging.HeaderTenantID))
		}
	}
	require.Equal(t, 1, found, "one update event for the link")
}

// A hand edit that commits while the link holds its read of the product is not lost: every product
// read-modify-write locks the row, so the edit waits for the link and then lands on top of it (the maker
// and the rename of the hand edit both stand). Without the lock the link wrote its stale copy over both.
func TestProductRepository_LinkMaker_HandEditDuringTheLinkIsNotLost(t *testing.T) {
	rig := newStockRig(t)
	waiting := rig.importedProduct(t, product.ImportSpec{Active: true, Name: "Orig Name", PendingMakerKey: "SUP-RACE"})
	require.NoError(t, rig.products.AddMany(rig.ctx, rig.tid, []*product.Product{waiting}))

	loaded, release := make(chan struct{}), make(chan struct{})
	linked, edited := make(chan error, 1), make(chan error, 1)
	go func() {
		linked <- rig.products.UpdateByID(rig.ctx, rig.tid, waiting.ID(), func(p *product.Product) (bool, error) {
			close(loaded)
			<-release
			return p.LinkMaker("SUP-RACE", "Acme Labs", rig.actor, fixedNow)
		})
	}()
	<-loaded
	go func() {
		edited <- rig.products.UpdateByID(rig.ctx, rig.tid, waiting.ID(), func(p *product.Product) (bool, error) {
			maker, name := "By Hand", "Hand Renamed"
			return true, p.Update(rig.actor, product.UpdateSpec{Manufacturer: &maker, Name: &name}, fixedNow)
		})
	}()
	select {
	case err := <-edited:
		require.NoError(t, err) // no lock: the edit committed under the link's read
	case <-time.After(750 * time.Millisecond): // arch-test:wait-justified — gives an unlocked edit time to commit; the lock holds it back
	}
	close(release)
	require.NoError(t, <-linked)
	select {
	case err := <-edited:
		require.NoError(t, err)
	default:
	}
	// the edit may still be waiting for its turn; let it finish
	waitForProduct(t, rig, waiting.ID(), func(p *product.Product) bool { return p.Name() == "Hand Renamed" })
	got, err := rig.products.GetByID(rig.ctx, rig.tid, waiting.ID())
	require.NoError(t, err)
	require.Equal(t, "By Hand", got.Manufacturer(), "the hand maker stands")
	require.Equal(t, "Hand Renamed", got.Name(), "the rename stands")
}

func waitForProduct(t *testing.T, rig *stockRig, id product.ID, ok func(*product.Product) bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if got, err := rig.products.GetByID(rig.ctx, rig.tid, id); err == nil && ok(got) {
			return
		}
		time.Sleep(25 * time.Millisecond) // arch-test:wait-justified — poll inside a 10s deadline for the queued edit
	}
}

const makerSupplierUUID = "00000000-0000-0000-0000-0000000000b2"

// A batch an import landed without its maker keeps the key it waits on; the key read finds the company's
// waiting batches; the link persists the supplier, the maker and the cleared wait in one set-based
// transaction, bumps the version and writes the batch's own filled event; a person naming the maker ends
// the wait.
func TestBatchRepository_PendingMakerKey_RoundTripsAndRelinks(t *testing.T) {
	// arch-test:no-parallel — drains the shared outbox
	rig := newStockRig(t)
	pid := rig.product(t, product.Spec{DosageForm: "Tablet"})
	waiting := rig.importedBatch(t, pid, batch.ImportSpec{PendingMakerKey: "SUP-B"}, 0)
	other := rig.importedBatch(t, pid, batch.ImportSpec{PendingMakerKey: "SUP-C"}, 0)
	none := rig.importedBatch(t, pid, batch.ImportSpec{}, 0)

	got, err := rig.batches.GetByID(rig.ctx, rig.tid, waiting.ID())
	require.NoError(t, err)
	require.Equal(t, "SUP-B", got.PendingMakerKey())
	byKey, err := rig.batches.ListIDsByPendingMakerKeys(rig.ctx, rig.tid, []string{"SUP-B", "NOBODY"})
	require.NoError(t, err)
	require.Equal(t, map[string][]batch.ID{"SUP-B": {waiting.ID()}}, byKey)
	keys, err := rig.batches.ListPendingMakerKeys(rig.ctx, rig.tid, []batch.ID{waiting.ID(), other.ID(), none.ID()})
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"SUP-B", "SUP-C"}, keys)

	maker := batch.MakerFacts{Link: batch.MakerLanded, SupplierID: makerSupplierUUID, Name: "Acme Labs", MfgLicence: "ML-9"}
	require.NoError(t, rig.batches.UpdateByIDs(rig.ctx, rig.tid, []batch.ID{waiting.ID(), other.ID(), none.ID()}, func(b *batch.Batch) (bool, error) {
		return b.LinkMaker("SUP-B", maker, rig.actor, fixedNow)
	}))
	got, err = rig.batches.GetByID(rig.ctx, rig.tid, waiting.ID())
	require.NoError(t, err)
	require.Equal(t, makerSupplierUUID, got.SupplierID())
	require.Equal(t, "Acme Labs", got.ManufacturerName())
	require.Equal(t, "ML-9", got.ManufacturingLicenceNumber())
	require.Empty(t, got.PendingMakerKey())
	require.Equal(t, waiting.Version()+1, got.Version())
	still, err := rig.batches.GetByID(rig.ctx, rig.tid, other.ID())
	require.NoError(t, err)
	require.Equal(t, "SUP-C", still.PendingMakerKey(), "a batch waiting on another key is left alone")
	require.Equal(t, other.Version(), still.Version())

	var filled int
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, repoFixture(t)) {
		if row.Message.Metadata.Get(messaging.HeaderEventType) != "inventory.batch_filled.v1" {
			continue
		}
		var payload struct {
			BatchID string `json:"batch_id"`
		}
		require.NoError(t, json.Unmarshal(row.Message.Payload, &payload))
		if payload.BatchID == waiting.ID().String() {
			filled++
		}
	}
	require.Equal(t, 1, filled, "the link writes the batch's own filled event")

	name := "By Hand Pharma"
	require.NoError(t, rig.batches.UpdateByID(rig.ctx, rig.tid, other.ID(), func(b *batch.Batch) (bool, error) {
		return true, b.Fill(rig.actor, batch.Fill{ManufacturerName: &name}, fixedNow)
	}))
	byKey, err = rig.batches.ListIDsByPendingMakerKeys(rig.ctx, rig.tid, []string{"SUP-C"})
	require.NoError(t, err)
	require.Empty(t, byKey, "a hand-named maker no longer waits")
}

// UpdateByIDs is all or nothing: one failing aggregate rolls every other link of the call back.
func TestProductRepository_UpdateByIDs_RollsBackAsAWhole(t *testing.T) {
	rig := newStockRig(t)
	a := rig.importedProduct(t, product.ImportSpec{Active: true, PendingMakerKey: "SUP-ROLL"})
	b := rig.importedProduct(t, product.ImportSpec{Active: true, PendingMakerKey: "SUP-ROLL"})
	require.NoError(t, rig.products.AddMany(rig.ctx, rig.tid, []*product.Product{a, b}))
	boom := errors.New("boom")
	calls := 0
	err := rig.products.UpdateByIDs(rig.ctx, rig.tid, []product.ID{a.ID(), b.ID()}, func(p *product.Product) (bool, error) {
		calls++
		if calls == 2 {
			return false, boom
		}
		return p.LinkMaker("SUP-ROLL", "Acme", rig.actor, fixedNow)
	})
	require.ErrorIs(t, err, boom)
	byKey, err := rig.products.ListIDsByPendingMakerKeys(rig.ctx, rig.tid, []string{"SUP-ROLL"})
	require.NoError(t, err)
	require.Len(t, byKey["SUP-ROLL"], 2, "nothing linked")
	keys, err := rig.products.ListPendingMakerKeys(rig.ctx, rig.tid, []product.ID{a.ID(), b.ID()})
	require.NoError(t, err)
	require.Equal(t, []string{"SUP-ROLL"}, keys)
}

type factsByKey map[string]command.SupplierFact

func (f factsByKey) Facts(_ context.Context, _ tenant.ID, ask command.SupplierFactsAsk) (command.SupplierFactSet, error) {
	out := command.SupplierFactSet{ByKey: map[string]command.SupplierFact{}, ByName: map[string]command.SupplierFact{}}
	for _, k := range ask.Keys {
		if s, ok := f[k]; ok {
			out.ByKey[k] = s
		}
	}
	return out, nil
}

// countingProducts and countingBatches record the size of every UpdateByIDs call: each is one transaction.
type countingProducts struct {
	product.Repository
	calls []int
}

func (c *countingProducts) UpdateByIDs(ctx context.Context, tid tenant.ID, ids []product.ID, fn func(*product.Product) (bool, error)) error {
	c.calls = append(c.calls, len(ids))
	return c.Repository.UpdateByIDs(ctx, tid, ids, fn)
}

type countingBatches struct {
	batch.Repository
	calls []int
}

func (c *countingBatches) UpdateByIDs(ctx context.Context, tid tenant.ID, ids []batch.ID, fn func(*batch.Batch) (bool, error)) error {
	c.calls = append(c.calls, len(ids))
	return c.Repository.UpdateByIDs(ctx, tid, ids, fn)
}

// A maker named by 2000 products and 2000 batches is linked in set-based chunks of one transaction each
// (500 records at most), not one transaction per record, so it fits one handler attempt on any runner.
func TestLinkMakers_TwoThousandProductsAndBatchesFitOneHandlerAttempt(t *testing.T) {
	rig := newStockRig(t)
	company := pgtest.Rows{Where: "tenant_id = $1::uuid", Args: []any{rig.tid.String()}}
	sharedPG.GiveBack(t, pgtest.Rows{Table: "inventory.batches", Where: company.Where, Args: company.Args},
		pgtest.Rows{Table: "inventory.products", Where: company.Where, Args: company.Args})
	const n = 2000
	products := make([]*product.Product, 0, n)
	for range n {
		products = append(products, rig.importedProduct(t, product.ImportSpec{Active: true, PendingMakerKey: "SUP-MANY"}))
	}
	require.NoError(t, rig.products.AddMany(rig.ctx, rig.tid, products))
	pid := products[0].ID()
	batches := make([]*batch.Batch, 0, n)
	for i := range n {
		b, err := batch.NewImported(batch.ID(ids.NewV7().String()), pid, rig.tid, rig.actor, uuid.Nil, testOrigin(),
			batch.ImportSpec{BatchNumber: fmt.Sprintf("NB-%d", i), PendingMakerKey: "SUP-MANY"}, fixedNow)
		require.NoError(t, err)
		batches = append(batches, b)
	}
	require.NoError(t, rig.batches.AddMany(rig.ctx, rig.tid, batches))

	countP, countB := &countingProducts{Repository: rig.products}, &countingBatches{Repository: rig.batches}
	h := command.NewLinkMakersHandler(countP, countB,
		factsByKey{"SUP-MANY": {ID: makerSupplierUUID, Name: "Acme Labs", MfgLicence: "ML-9"}}, func() time.Time { return fixedNow })
	ctx, cancel := context.WithTimeout(rig.ctx, time.Minute) // a bound against a hang, not an assertion
	defer cancel()
	out, err := h.Handle(ctx, command.LinkMakersCommand{TenantID: rig.tid, Actor: bulkimport.Actor{MembershipID: uuid.MustParse(rig.actor.String())}, SupplierKeys: []string{"SUP-MANY"}})
	require.NoError(t, err)
	// The measure is structural, not wall-clock: 2000 products and 2000 batches are 4 + 4 transactions of at
	// most 500 records (each UpdateByIDs is one), never one transaction per record.
	require.Equal(t, []int{500, 500, 500, 500}, countP.calls)
	require.Equal(t, []int{500, 500, 500, 500}, countB.calls)
	require.Len(t, out.Linked, 1)
	require.Len(t, out.Linked[0].ProductIDs, n)
	require.Len(t, out.Linked[0].BatchIDs, n)
	left, err := rig.products.ListIDsByPendingMakerKeys(rig.ctx, rig.tid, []string{"SUP-MANY"})
	require.NoError(t, err)
	require.Empty(t, left)
}
