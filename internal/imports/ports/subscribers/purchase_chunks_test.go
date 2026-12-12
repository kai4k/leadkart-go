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
	purchaseevents "github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

func newPurchaseSub() (*subscribers.PurchaseChunksSubscriber, *importlogtest.FakeRepository) {
	repo := importlogtest.NewFakeRepository()
	return subscribers.NewPurchaseChunksSubscriber(command.NewRecordChunkHandler(inlineUoW{}, repo.Chunks(), repo), silentLog()), repo
}

func suppliersChunk(importID uuid.UUID, created, failed int, retry bool, when time.Time) bulkimport.ChunkFacts {
	f := chunk(importID, created, failed, !retry, when)
	f.Kind, f.Retry = bulkimport.KindSuppliers, retry
	return f
}

// A supplier import's chunks land in its one log line: the committed chunk its created rows (complete
// and incomplete) and its held rows, a redelivery nothing, and a retry from the inbox moves its rows
// from failed to created.
func TestPurchaseChunks_RecordEachChunkOnce(t *testing.T) {
	t.Parallel()
	sub, repo := newPurchaseSub()
	tid, importID := uuid.New(), uuid.New()
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	committed := &purchaseevents.SuppliersImportedV1{ChunkFacts: suppliersChunk(importID, 3, 2, false, at), TenantIDClaim: tid}
	committed.Incomplete = 1
	retry := &purchaseevents.SuppliersImportedV1{ChunkFacts: suppliersChunk(importID, 1, 0, true, at.Add(time.Hour)), TenantIDClaim: tid}
	for _, evt := range []*purchaseevents.SuppliersImportedV1{committed, committed, retry} {
		if err := sub.HandleSuppliersImported(ctx, evt); err != nil {
			t.Fatalf("handle: %v", err)
		}
	}
	e, err := repo.GetByID(t.Context(), tenant.ID(tid.String()), importlog.ID(importID.String()))
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if e.Kind() != "suppliers" || e.Created() != 4 || e.Failed() != 1 || e.Status() != importlog.StatusDone {
		t.Fatalf("entry = %s created %d failed %d %s; want suppliers, 4, 1, done", e.Kind(), e.Created(), e.Failed(), e.Status())
	}
}

func TestPurchaseChunks_RefuseAnotherTenantsChunk(t *testing.T) {
	t.Parallel()
	sub, repo := newPurchaseSub()
	ctx := tenancy.WithID(t.Context(), tenancy.ID(uuid.NewString()))
	err := sub.HandleSuppliersImported(ctx, &purchaseevents.SuppliersImportedV1{ChunkFacts: suppliersChunk(uuid.New(), 1, 0, false, at), TenantIDClaim: uuid.New()})
	if err == nil || !messaging.IsNonRetryable(err) || repo.ChunkCount() != 0 {
		t.Fatalf("err = %v, chunks %d; want a non-retryable refusal, nothing recorded", err, repo.ChunkCount())
	}
}

func TestPurchaseChunks_HandlerIsNamedAndReplaySafe(t *testing.T) {
	t.Parallel()
	sub, _ := newPurchaseSub()
	hs := subscribers.PurchaseHandlers(sub)
	if len(hs) != 1 || hs[0].HandlerName() != "imports.subscribers.SuppliersImported" {
		t.Fatalf("handlers = %v", hs)
	}
	if got := messaging.ReplaySafeHandlerNames(hs); len(got) != 1 {
		t.Fatalf("replay-safe handlers = %v, want it", got)
	}
}
