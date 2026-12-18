package subscribers_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog/importlogtest"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox/inboxtest"
	"github.com/leadkart/leadkart-go/internal/imports/ports/subscribers"
	purchaseevents "github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

// txProbe is a unit of work that notes when a transaction is open, and the steps that ran in it.
type txProbe struct {
	open  bool
	begun int
	steps []string
}

func (p *txProbe) WithinTenantTx(ctx context.Context, _ string, fn func(context.Context) error) error {
	p.begun++
	p.open = true
	defer func() { p.open = false }()
	return fn(ctx)
}

func (p *txProbe) note(step string) {
	if p.open {
		step += " (in tx)"
	}
	p.steps = append(p.steps, step)
}

// probedLedger and probedInbox note the writes the inbox's apply and the log's record make.
type probedLedger struct {
	importlog.ChunkLedger
	p *txProbe
}

func (l probedLedger) ExistsChunk(ctx context.Context, tid tenant.ID, chunk string) (bool, error) {
	l.p.note("apply reads the chunk ledger")
	return l.ChunkLedger.ExistsChunk(ctx, tid, chunk)
}

func (l probedLedger) Add(ctx context.Context, tid tenant.ID, id importlog.ID, c importlog.Chunk) (bool, error) {
	l.p.note("record writes the chunk ledger")
	return l.ChunkLedger.Add(ctx, tid, id, c)
}

type probedInbox struct {
	*inboxtest.FakeRepository
	p *txProbe
}

func (r probedInbox) AddMany(ctx context.Context, rows ...*inbox.Row) (int, error) {
	r.p.note("apply adds the held rows")
	return r.FakeRepository.AddMany(ctx, rows...)
}

// The inbox's apply and the log's record of one chunk event run in ONE tenant transaction: the same
// chunk ledger read by the apply and written by the record, the held rows and the log line with them.
func TestChunkSubscribers_RecordAndApplyInOneTransaction(t *testing.T) {
	t.Parallel()
	repo, p := importlogtest.NewFakeRepository(), &txProbe{}
	ingest := newIngestOver(p, repo, probedInbox{inboxtest.NewFakeRepository(), p}, probedLedger{repo.Chunks(), p})
	sub := subscribers.NewPurchaseChunksSubscriber(ingest)
	tid, importID := uuid.New(), uuid.New()
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	f := suppliersChunk(importID, 0, 1, false, at)
	f.Holds = []bulkimport.Held{{SourceKey: "S1", Payload: json.RawMessage(`{"source_key":"S1"}`),
		Reasons: []bulkimport.Reason{{Code: bulkimport.CodeInvalid, Field: "gstin"}}}}

	require.NoError(t, sub.HandleSuppliersImported(ctx, &purchaseevents.SuppliersImportedV1{ChunkFacts: f, TenantIDClaim: tid}))

	require.Equal(t, 1, p.begun, "one transaction for the apply and the record")
	require.Equal(t, []string{"apply reads the chunk ledger (in tx)", "apply adds the held rows (in tx)",
		"record writes the chunk ledger (in tx)"}, p.steps)
	e, err := repo.GetByID(t.Context(), tenant.ID(tid.String()), importlog.ID(importID.String()))
	require.NoError(t, err)
	require.Equal(t, 1, e.Failed())
}

// Every kind that lands per row has a subscriber on its module's chunk event, and the event of the
// retired opening_bills kind has none.
func TestChunkSubscribers_EveryPerRowKindHasOne(t *testing.T) {
	t.Parallel()
	repo := importlogtest.NewFakeRepository()
	ingest := newIngest(repo)
	var handlers []cqrs.EventHandler
	handlers = append(handlers, subscribers.Handlers(subscribers.NewIdentityChunksSubscriber(ingest))...)
	handlers = append(handlers, subscribers.PurchaseHandlers(subscribers.NewPurchaseChunksSubscriber(ingest))...)
	handlers = append(handlers, subscribers.InventoryHandlers(subscribers.NewInventoryChunksSubscriber(ingest))...)
	handlers = append(handlers, subscribers.OrdersHandlers(subscribers.NewOrdersChunksSubscriber(ingest))...)
	handlers = append(handlers, subscribers.CRMHandlers(subscribers.NewCRMChunksSubscriber(ingest))...)
	topics := make([]string, 0, len(handlers))
	names := map[string]bool{}
	for _, h := range handlers {
		evt, ok := h.NewEvent().(interface{ Topic() string })
		require.True(t, ok, "%s: an event with a topic", h.HandlerName())
		topics = append(topics, evt.Topic())
		require.False(t, names[h.HandlerName()], "%s named twice", h.HandlerName())
		names[h.HandlerName()] = true
	}

	owner := map[bulkimport.Kind]string{
		bulkimport.KindSuppliers: "purchase", bulkimport.KindOpeningPayables: "purchase",
		bulkimport.KindProducts: "inventory", bulkimport.KindBatches: "inventory",
		bulkimport.KindCustomerAccounts: "orders", bulkimport.KindOpeningReceivables: "orders",
		bulkimport.KindCustomers: "crm", bulkimport.KindLeads: "crm", bulkimport.KindLeadFollowUps: "crm",
	}
	for _, k := range bulkimport.Kinds() {
		if !k.LandsPerRow() {
			continue
		}
		require.NotEmpty(t, owner[k], "%s: name its module in this test", k)
		require.Contains(t, topics, owner[k]+"."+string(k)+"_imported.v1", "kind %s has a chunk subscriber", k)
	}
	require.False(t, slices.Contains(topics, "orders.opening_bills_imported.v1"), "opening_bills is unsubscribed")
	require.Contains(t, topics, "identity.members_imported.v1", "the team import still reaches the log")
}

// holdsOf is n distinct to-fix rows: a per-row chunk's failed count is the held rows new to the inbox
// (design 2026-12-12 §4.2.3), so a chunk that fails n rows carries n holds.
func holdsOf(n int) []bulkimport.Held {
	out := make([]bulkimport.Held, n)
	for i := range out {
		key := fmt.Sprintf("H%d", i)
		out[i] = bulkimport.Held{SourceKey: key, Payload: json.RawMessage(`{"source_key":"` + key + `"}`),
			Reasons: []bulkimport.Reason{{Code: bulkimport.CodeInvalid, Field: "name"}}}
	}
	return out
}
