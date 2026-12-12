package subscribers_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog/importlogtest"
	"github.com/leadkart/leadkart-go/internal/imports/ports/subscribers"
	inventoryevents "github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

func catalogChunk(importID uuid.UUID, kind bulkimport.Kind, created, failed int, last bool, when time.Time) bulkimport.ChunkFacts {
	return bulkimport.ChunkFacts{ImportID: importID, ChunkID: uuid.New(), Kind: kind, FileName: "nemo.xlsx",
		ActorMembershipID: uuid.New(), Created: created, Failed: failed, LastChunk: last, At: when}
}

// Inventory's catalogue chunks land in their import's log line, each counted once.
func TestInventoryChunks_RecordEachChunkOnce(t *testing.T) {
	t.Parallel()
	repo := importlogtest.NewFakeRepository()
	sub := subscribers.NewInventoryChunksSubscriber(command.NewRecordChunkHandler(inlineUoW{}, repo.Chunks(), repo), silentLog())
	tid, products, batches := uuid.New(), uuid.New(), uuid.New()
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))

	p := &inventoryevents.ProductsImportedV1{ChunkFacts: catalogChunk(products, bulkimport.KindProducts, 40, 2, true, at), TenantIDClaim: tid}
	b := &inventoryevents.BatchesImportedV1{ChunkFacts: catalogChunk(batches, bulkimport.KindBatches, 9, 1, true, at.Add(time.Minute)), TenantIDClaim: tid}
	for _, step := range []func() error{
		func() error { return sub.HandleProductsImported(ctx, p) },
		func() error { return sub.HandleProductsImported(ctx, p) },
		func() error { return sub.HandleBatchesImported(ctx, b) },
	} {
		if err := step(); err != nil {
			t.Fatalf("handle: %v", err)
		}
	}
	for _, want := range []struct {
		id              uuid.UUID
		kind            bulkimport.Kind
		created, failed int
	}{{products, bulkimport.KindProducts, 40, 2}, {batches, bulkimport.KindBatches, 9, 1}} {
		e, err := repo.GetByID(t.Context(), tenant.ID(tid.String()), importlog.ID(want.id.String()))
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		if e.Kind() != string(want.kind) || e.Created() != want.created || e.Failed() != want.failed {
			t.Fatalf("entry = %s created %d failed %d; want %s %d %d", e.Kind(), e.Created(), e.Failed(), want.kind, want.created, want.failed)
		}
	}
}

// An event naming another tenant than its envelope is refused for good and records nothing.
func TestInventoryChunks_TheEnvelopeTenantDecides(t *testing.T) {
	t.Parallel()
	repo := importlogtest.NewFakeRepository()
	sub := subscribers.NewInventoryChunksSubscriber(command.NewRecordChunkHandler(inlineUoW{}, repo.Chunks(), repo), silentLog())
	ctx := tenancy.WithID(t.Context(), tenancy.ID(uuid.NewString()))
	ev := &inventoryevents.BatchesImportedV1{ChunkFacts: catalogChunk(uuid.New(), bulkimport.KindBatches, 1, 0, true, at), TenantIDClaim: uuid.New()}
	err := sub.HandleBatchesImported(ctx, ev)
	if !messaging.IsNonRetryable(err) {
		t.Fatalf("err = %v; want a non-retryable refusal", err)
	}
}

// The worker routes Inventory's two chunk events to these handlers: each handler decodes the event
// whose wire alias the inventory outbox stamps (the event processor picks a handler by that name),
// and both are named and replay-safe.
func TestInventoryChunks_HandlersRouteTheCatalogueChunkEvents(t *testing.T) {
	t.Parallel()
	repo := importlogtest.NewFakeRepository()
	hs := subscribers.InventoryHandlers(subscribers.NewInventoryChunksSubscriber(command.NewRecordChunkHandler(inlineUoW{}, repo.Chunks(), repo), silentLog()))
	names := messaging.NewWireAliasMarshaler()
	want := []struct{ handler, alias string }{
		{"imports.subscribers.ProductsImported", names.Name(inventoryevents.ProductsImportedV1{})},
		{"imports.subscribers.BatchesImported", names.Name(inventoryevents.BatchesImportedV1{})},
	}
	if len(hs) != len(want) {
		t.Fatalf("handlers = %d, want %d", len(hs), len(want))
	}
	for i, w := range want {
		if hs[i].HandlerName() != w.handler || names.Name(hs[i].NewEvent()) != w.alias {
			t.Fatalf("handler %d = %s for %s, want %s for %s", i, hs[i].HandlerName(), names.Name(hs[i].NewEvent()), w.handler, w.alias)
		}
	}
	if want[0].alias != "inventory.products_imported.v1" || want[1].alias != "inventory.batches_imported.v1" {
		t.Fatalf("aliases = %s, %s", want[0].alias, want[1].alias)
	}
	if got := messaging.ReplaySafeHandlerNames(hs); len(got) != 2 {
		t.Fatalf("replay-safe handlers = %v, want both", got)
	}
	if subscribers.InventoryHandlers(nil) != nil {
		t.Fatal("a nil subscriber registers no handler")
	}
}
