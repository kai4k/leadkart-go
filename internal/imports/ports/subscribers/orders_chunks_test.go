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
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

func newOrdersSub() (*subscribers.OrdersChunksSubscriber, *importlogtest.FakeRepository) {
	repo := importlogtest.NewFakeRepository()
	return subscribers.NewOrdersChunksSubscriber(command.NewRecordChunkHandler(inlineUoW{}, repo.Chunks(), repo), silentLog()), repo
}

func customersChunk(importID uuid.UUID, created, incomplete, failed int, last bool, when time.Time) bulkimport.ChunkFacts {
	return bulkimport.ChunkFacts{ImportID: importID, ChunkID: uuid.New(), Kind: bulkimport.KindCustomerAccounts,
		FileName: "customers.xlsx", ActorMembershipID: uuid.New(), Created: created, Incomplete: incomplete, Failed: failed,
		LastChunk: last, At: when}
}

// Each landed customer_accounts chunk adds its counts to the import's one log line, once.
func TestOrdersChunks_RecordEachChunkOnce(t *testing.T) {
	t.Parallel()
	sub, repo := newOrdersSub()
	tid, importID := uuid.New(), uuid.New()
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	c1 := &ordersevents.CustomerAccountsImportedV1{ChunkFacts: customersChunk(importID, 3, 1, 2, false, at), TenantID: tid.String()}
	c2 := &ordersevents.CustomerAccountsImportedV1{ChunkFacts: customersChunk(importID, 4, 0, 0, true, at.Add(time.Minute)), TenantID: tid.String()}
	for _, evt := range []*ordersevents.CustomerAccountsImportedV1{c1, c2, c2} {
		if err := sub.HandleCustomerAccountsImported(ctx, evt); err != nil {
			t.Fatalf("handle: %v", err)
		}
	}
	e, err := repo.GetByID(t.Context(), tenant.ID(tid.String()), importlog.ID(importID.String()))
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if e.Created() != 7 || e.Failed() != 2 || e.Kind() != string(bulkimport.KindCustomerAccounts) {
		t.Fatalf("entry = created %d failed %d kind %s; want 7, 2, customer_accounts", e.Created(), e.Failed(), e.Kind())
	}
}

// The envelope's tenant decides: an event naming another tenant is refused for good and records nothing.
func TestOrdersChunks_RefuseAnotherTenant(t *testing.T) {
	t.Parallel()
	sub, repo := newOrdersSub()
	ctx := tenancy.WithID(t.Context(), tenancy.ID(uuid.NewString()))
	err := sub.HandleCustomerAccountsImported(ctx, &ordersevents.CustomerAccountsImportedV1{
		ChunkFacts: customersChunk(uuid.New(), 1, 0, 0, false, at), TenantID: uuid.NewString()})
	if err == nil || !messaging.IsNonRetryable(err) || repo.ChunkCount() != 0 {
		t.Fatalf("err = %v, chunks %d; want a non-retryable refusal, nothing recorded", err, repo.ChunkCount())
	}
}

func TestOrdersChunks_HandlerIsNamedAndReplaySafe(t *testing.T) {
	t.Parallel()
	sub, _ := newOrdersSub()
	hs := subscribers.OrdersHandlers(sub)
	if len(hs) != 2 || hs[0].HandlerName() != "imports.subscribers.CustomerAccountsImported" ||
		hs[1].HandlerName() != "imports.subscribers.OpeningBillsImported" {
		t.Fatalf("handlers = %v", hs)
	}
	if got := messaging.ReplaySafeHandlerNames(hs); len(got) != 2 {
		t.Fatalf("replay-safe handlers = %v", got)
	}
	if subscribers.OrdersHandlers(nil) != nil {
		t.Fatal("a nil subscriber registers no handler")
	}
}

// Each landed opening_bills chunk adds its counts to its import's log line, once, under its kind.
func TestOrdersChunks_RecordOpeningBillsChunks(t *testing.T) {
	t.Parallel()
	sub, repo := newOrdersSub()
	tid, importID := uuid.New(), uuid.New()
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	facts := customersChunk(importID, 5, 0, 1, true, at)
	facts.Kind, facts.FileName = bulkimport.KindOpeningReceivables, "open-bills.xlsx"
	evt := &ordersevents.OpeningBillsImportedV1{ChunkFacts: facts, TenantID: tid.String(),
		ReceivableIDs: []uuid.UUID{uuid.New()}, PayableIDs: []uuid.UUID{uuid.New()}}
	for range 2 {
		if err := sub.HandleOpeningBillsImported(ctx, evt); err != nil {
			t.Fatalf("handle: %v", err)
		}
	}
	e, err := repo.GetByID(t.Context(), tenant.ID(tid.String()), importlog.ID(importID.String()))
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if e.Created() != 5 || e.Failed() != 1 || e.Kind() != string(bulkimport.KindOpeningReceivables) {
		t.Fatalf("entry = created %d failed %d kind %s; want 5, 1, opening_bills", e.Created(), e.Failed(), e.Kind())
	}
	other := tenancy.WithID(t.Context(), tenancy.ID(uuid.NewString()))
	if err := sub.HandleOpeningBillsImported(other, evt); err == nil || !messaging.IsNonRetryable(err) {
		t.Fatalf("another tenant's envelope = %v; want a non-retryable refusal", err)
	}
}
