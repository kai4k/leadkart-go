//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; each case is a handful of short
// tenant-scoped statements on a fresh tenant.

package adapters_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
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
