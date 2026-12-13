//go:build integration

// SQL-CONTRACT COVERAGE for this file (ADR 0062, design 2026-12-12 §4.2.3 and §6): the inbox
// projection's two operating limits against real Postgres: the largest chunk event (500 held rows of
// the longest the 1 MiB request body allows) travels the production marshaler, the outbox and the
// forwarder whole and lands in the inbox, and a chunk event redelivered, or the same hold arriving
// under a new chunk, leaves one open row.
//
// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn
//   timeouts + package-level `task ci:test:int -timeout=15m` bound execution; the forwarder wait is a
//   bounded select.
//
// arch-test:no-synctest — real Postgres round trips and a real forwarder; virtual time cannot model them.

package adapters_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/httpmw"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/imports/adapters"
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
	"github.com/leadkart/leadkart-go/internal/imports/ports/subscribers"
	inventoryevents "github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

// largestHold is a held row as long as 500 of them fit one request body (the chunk's rows and the
// request's own members in [httpmw.DefaultMaxBodyBytes]), with every kind of reason a hold carries.
func largestHold(i, rowBytes int) bulkimport.Held {
	head := fmt.Sprintf(`{"source_key":"K%04d","name":"`, i)
	const tail = `"}`
	// "&" is the worst byte: encoding/json writes it as \u0026 (six bytes) in a json.RawMessage, as it does "<" and ">"
	// (pharma names carry "&" routinely).
	payload := head + strings.Repeat("&", rowBytes-len(head)-len(tail)) + tail
	return bulkimport.Held{
		SourceKey: fmt.Sprintf("K%04d", i),
		Payload:   json.RawMessage(payload),
		Reasons: []bulkimport.Reason{
			{Code: bulkimport.CodeInvalid, Field: "mrp"},
			{Code: bulkimport.CodeInvalid, Field: "gst_rate"},
			{Code: bulkimport.CodeInvalid, Field: "hsn_code"},
			// a products row can carry one reason per invalid member: ten more
			{Code: bulkimport.CodeInvalid, Field: "m1"}, {Code: bulkimport.CodeInvalid, Field: "m2"}, {Code: bulkimport.CodeInvalid, Field: "m3"},
			{Code: bulkimport.CodeInvalid, Field: "m4"}, {Code: bulkimport.CodeInvalid, Field: "m5"}, {Code: bulkimport.CodeInvalid, Field: "m6"},
			{Code: bulkimport.CodeInvalid, Field: "m7"}, {Code: bulkimport.CodeInvalid, Field: "m8"}, {Code: bulkimport.CodeInvalid, Field: "m9"},
			{Code: bulkimport.CodeInvalid, Field: "m10"},
			{Code: bulkimport.CodeClashesWith, Field: "sku", RecordID: uuid.NewString()},
			{Code: bulkimport.CodeWaitingFor, Field: "manufacturer_key", Ref: &bulkimport.Ref{Kind: bulkimport.KindSuppliers, SourceKey: "S1"}},
		},
		WaitingFor: &bulkimport.Ref{Kind: bulkimport.KindSuppliers, SourceKey: "S1"},
	}
}

// handlerTimeout is the router's per-attempt bound for a handler (messaging.Deps.HandlerTimeout default).
const handlerTimeout = 5 * time.Second

// TestImports_LargestChunkEventFitsTheOutbox commits the largest chunk the contract allows (500 held
// rows at the longest row the body limit leaves) as one event through the production marshaler into the
// outbox, drains it through the real forwarder, and applies what arrives: 500 open inbox rows, the
// payloads byte for byte.
func TestImports_LargestChunkEventFitsTheOutbox(t *testing.T) {
	// arch-test:no-parallel — the forwarder drains the whole shared outbox, so it runs before the parallel tests resume.
	r := newProjectionRig(t)
	pool := importsPool(t)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()

	rowBytes := (httpmw.DefaultMaxBodyBytes-1024)/bulkimport.MaxRows - 1 // the request's own members and the commas
	holds := make([]bulkimport.Held, bulkimport.MaxRows)
	for i := range holds {
		holds[i] = largestHold(i, rowBytes)
	}
	importID := uuid.New()
	evt := inventoryevents.ProductsImportedV1{
		ChunkFacts: bulkimport.ChunkFacts{ImportID: importID, ChunkID: uuid.New(), Kind: bulkimport.KindProducts, FileName: "largest.xlsx",
			ActorMembershipID: r.actor, Failed: len(holds), LastChunk: true, At: t0, Holds: holds},
		TenantIDClaim: uuid.MustParse(r.tid.String()),
	}

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	require.NoError(t, messaging.PublishOutbox(ctx, tx, inventoryevents.Topic, evt.TenantIDClaim, []inventoryevents.ProductsImportedV1{evt}))
	require.NoError(t, tx.Commit(ctx))

	queued := messagingtest.RowsForTopic(messagingtest.DrainOutbox(ctx, t, pool), inventoryevents.Topic)
	require.Len(t, queued, 1, "one event per chunk, never one per row")
	size := len(queued[0].Message.Payload)
	t.Logf("the largest chunk event is %d bytes (%.2f MiB)", size, float64(size)/(1<<20))
	require.Greater(t, size, httpmw.DefaultMaxBodyBytes/2, "the test must carry the weight of a full chunk")
	// the worst case measured: every payload byte an escaped "&" (six wire bytes) and fifteen reasons a row
	require.Less(t, size, 8*httpmw.DefaultMaxBodyBytes, "a chunk event stays within the measured worst case")

	bus := messaging.NewPubSub(watermill.NopLogger{})
	t.Cleanup(func() { _ = bus.Close() })
	msgs, err := bus.Subscribe(ctx, inventoryevents.Topic)
	require.NoError(t, err)
	fwd, err := messaging.NewOutboxForwarder(pool, bus, watermill.NopLogger{})
	require.NoError(t, err)
	done := make(chan struct{})
	runCtx, stop := context.WithCancel(ctx)
	go func() {
		defer close(done)
		if err := fwd.Run(runCtx); err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("forwarder: %v", err)
		}
	}()
	t.Cleanup(func() { stop(); <-done; _ = fwd.Close() }) // a forwarder left subscribed would claim a later test's outbox row

	var got inventoryevents.ProductsImportedV1
	select {
	case msg := <-msgs:
		require.Equal(t, inventoryevents.ProductsImportedV1{}.Topic(), msg.Metadata.Get(messaging.HeaderEventType))
		require.NoError(t, messaging.NewWireAliasMarshaler().Unmarshal(msg, &got))
		require.Len(t, got.Holds, bulkimport.MaxRows)
		for i, h := range got.Holds {
			require.JSONEq(t, string(holds[i].Payload), string(h.Payload), "row %d", i)
			require.Len(t, h.Reasons, 15)
		}
		applyStart := time.Now()
		subscriber := subscribers.NewInventoryChunksSubscriber(newIngest(t, r.tx, adapters.NewImportLogRepository(pool, r.tx)))
		require.NoError(t, subscriber.HandleProductsImported(tenancy.WithID(ctx, tenancy.ID(r.tid.String())), &got))
		require.Less(t, time.Since(applyStart), handlerTimeout, "the apply of the largest chunk fits one handler attempt")
		msg.Ack()
	case <-time.After(60 * time.Second):
		t.Fatal("the forwarder never delivered the largest chunk event")
	}

	keys := make([]string, len(holds))
	for i, h := range holds {
		keys[i] = h.SourceKey
	}
	open, err := r.rows.ListOpenByKeys(ctx, r.tid, string(bulkimport.KindProducts), keys)
	require.NoError(t, err)
	require.Len(t, open, bulkimport.MaxRows, "every held row is an open inbox row")

	deadline := time.Now().Add(15 * time.Second)
	// arch-test:wait-justified — bounded poll for the forwarder to delete the acknowledged row
	for len(messagingtest.RowsForTopic(messagingtest.DrainOutbox(ctx, t, pool), inventoryevents.Topic)) != 0 {
		require.True(t, time.Now().Before(deadline), "the acknowledged event never left the outbox")
		time.Sleep(100 * time.Millisecond) // arch-test:wait-justified — bounded poll above
	}
}

// A chunk event delivered again (the broker redelivers; the same chunk id) changes nothing, and the same
// hold arriving under a new chunk refreshes its open twin: one open row for the key either way.
//
// arch-test:parallel-safe — a fresh tenant and import ids, every table RLS-scoped, no shared outbox use.
func TestImportInbox_ProjectionRedeliveryKeepsOneOpenRow(t *testing.T) {
	t.Parallel()
	r := newProjectionRig(t)
	imp, chunk := uuid.New(), uuid.New()
	hold := []bulkimport.Held{held("R1", `{"source_key":"R1","mrp":"x"}`)}

	for range 3 { // the same chunk, three deliveries
		require.NoError(t, r.deliver(t, bulkimport.KindProducts, imp, bulkimport.ChunkFacts{ChunkID: chunk, Holds: hold}))
	}
	rows := r.rowsOf(t, bulkimport.KindProducts, "R1")
	require.Len(t, rows, 1)
	require.Equal(t, inbox.StatusOpen, rows[0].Status())
	require.Equal(t, 0, rows[0].Version(), "a redelivered chunk is dedupped before it touches the inbox")

	for range 2 { // the same hold under new chunks: the open twin is refreshed, never doubled
		require.NoError(t, r.deliver(t, bulkimport.KindProducts, imp, bulkimport.ChunkFacts{Holds: hold}))
	}
	rows = r.rowsOf(t, bulkimport.KindProducts, "R1")
	require.Len(t, rows, 1)
	require.Equal(t, inbox.StatusOpen, rows[0].Status())
	require.Equal(t, rows[0].ID(), r.rowsOf(t, bulkimport.KindProducts, "R1")[0].ID())

	// the claim then closes that one row, and a late redelivery of the hold cannot reopen it
	rec := uuid.NewString()
	require.NoError(t, r.deliver(t, bulkimport.KindProducts, imp, bulkimport.ChunkFacts{Created: 1, Claims: claim("R1", rec)}))
	require.NoError(t, r.deliver(t, bulkimport.KindProducts, imp, bulkimport.ChunkFacts{ChunkID: chunk, Holds: hold}))
	rows = r.rowsOf(t, bulkimport.KindProducts, "R1")
	require.Len(t, rows, 1)
	require.Equal(t, inbox.StatusResolved, rows[0].Status())
	require.Equal(t, rec, rows[0].RecordID())
}

// A retry that releases thousands of waiting rows (a manufacturer with its products) is one handler
// attempt: the listing, the grouping and the release events (500 rows each) fit the router's bound.
//
// arch-test:parallel-safe — a fresh tenant and import ids, every table RLS-scoped; the outbox rows it
// counts are its own tenant's.
func TestImportInbox_CascadeOfThousandsOfRowsFitsOneAttempt(t *testing.T) {
	t.Parallel()
	r := newProjectionRig(t)
	imp := uuid.New()
	const children = 3000
	parent := &bulkimport.Ref{Kind: bulkimport.KindSuppliers, SourceKey: "S1"}
	holds := make([]bulkimport.Held, children)
	for i := range holds {
		key := fmt.Sprintf("P%05d", i)
		holds[i] = bulkimport.Held{SourceKey: key, WaitingFor: parent,
			Payload: json.RawMessage(fmt.Sprintf(`{"source_key":%q,"name":%q,"manufacturer_key":"S1"}`, key, strings.Repeat("n", 900))),
			Reasons: []bulkimport.Reason{{Code: bulkimport.CodeWaitingFor, Field: "manufacturer_key", Ref: parent}}}
	}
	require.NoError(t, r.deliver(t, bulkimport.KindProducts, imp, bulkimport.ChunkFacts{Holds: holds}))

	start := time.Now()
	require.NoError(t, r.deliver(t, bulkimport.KindSuppliers, imp, bulkimport.ChunkFacts{Retry: true, Created: 1,
		CascadeKinds: []bulkimport.Kind{bulkimport.KindProducts}, Claims: claim("S1", uuid.NewString())}))
	require.Less(t, time.Since(start), handlerTimeout, "the cascade of %d rows fits one handler attempt", children)

	released := 0
	for _, row := range messagingtest.RowsForTopic(messagingtest.DrainOutbox(t.Context(), t, importsPool(t)), "imports.events") {
		if row.Message.Metadata.Get(messaging.HeaderTenantID) == r.tid.String() {
			released++
		}
	}
	require.Equal(t, children/bulkimport.MaxRows, released, "one release event per 500 rows")
}

// ADR 0067: the apply is idempotent on its own, not only behind the chunk ledger. One chunk applied
// twice with the ledger bypassed (apply handler called directly, nothing recorded) adds each held row
// once: the open ones on the twin index, the resolved ones on the row id.
//
// arch-test:parallel-safe — a fresh tenant and import ids, every table RLS-scoped.
func TestImportInbox_ApplyingOneChunkTwiceWithoutTheLedgerHoldsEachRowOnce(t *testing.T) {
	t.Parallel()
	r := newProjectionRig(t)
	imp := uuid.New()
	rec := uuid.NewString()
	// K1 is claimed already (its hold lands resolved, already there); K2 stays open.
	require.NoError(t, r.deliver(t, bulkimport.KindProducts, imp, bulkimport.ChunkFacts{Created: 1, Claims: claim("K1", rec)}))
	f := bulkimport.ChunkFacts{ImportID: imp, ChunkID: uuid.New(), Kind: bulkimport.KindProducts, ActorMembershipID: r.actor, At: t0,
		Failed: 2, Holds: []bulkimport.Held{held("K1", `{"source_key":"K1"}`), held("K2", `{"source_key":"K2"}`)}}
	for range 2 {
		err := r.tx.WithinTenantTx(t.Context(), r.tid.String(), func(ctx context.Context) error {
			_, err := r.apply.Handle(ctx, command.ApplyChunk{TenantID: r.tid, Kind: bulkimport.KindProducts, Facts: f})
			return err
		})
		require.NoError(t, err)
	}
	k1, k2 := r.rowsOf(t, bulkimport.KindProducts, "K1"), r.rowsOf(t, bulkimport.KindProducts, "K2")
	require.Len(t, k1, 1)
	require.Equal(t, inbox.StatusResolved, k1[0].Status())
	require.Len(t, k2, 1)
	require.Equal(t, inbox.StatusOpen, k2[0].Status())
}
