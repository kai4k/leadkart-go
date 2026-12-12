package command_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog/importlogtest"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox/inboxtest"
	"github.com/leadkart/leadkart-go/internal/imports/integrationevents"
)

// The inbox projection over the in-memory fakes: claims, holds, retried rows and the cascade, each
// order of delivery. The real statements, in a real transaction, are pinned by
// internal/imports/adapters' projection integration tests.

type fakeClaimedKeys struct{ keys map[string]string }

func (f *fakeClaimedKeys) AddMissing(_ context.Context, _ tenant.ID, kind bulkimport.Kind, claims []bulkimport.Claim) error {
	for _, c := range claims {
		if _, ok := f.keys[string(kind)+"/"+c.SourceKey]; !ok {
			f.keys[string(kind)+"/"+c.SourceKey] = c.RecordID
		}
	}
	return nil
}

func (f *fakeClaimedKeys) ListByKeys(_ context.Context, _ tenant.ID, kind bulkimport.Kind, keys []string) (map[string]string, error) {
	out := map[string]string{}
	for _, k := range keys {
		if rec, ok := f.keys[string(kind)+"/"+k]; ok {
			out[k] = rec
		}
	}
	return out, nil
}

type fakeOutbox struct{ events []integrationevents.Event }

func (f *fakeOutbox) EnqueueInTx(_ context.Context, events ...integrationevents.Event) error {
	f.events = append(f.events, events...)
	return nil
}

type applyRig struct {
	rows    *inboxtest.FakeRepository
	chunks  *importlogtest.FakeChunkLedger
	claimed *fakeClaimedKeys
	outbox  *fakeOutbox
	handler command.ApplyChunkHandler
	nextID  int
}

func newApplyRig(t *testing.T) *applyRig {
	t.Helper()
	r := &applyRig{rows: inboxtest.NewFakeRepository(), claimed: &fakeClaimedKeys{keys: map[string]string{}}, outbox: &fakeOutbox{}}
	r.chunks = importlogtest.NewFakeRepository().Chunks()
	r.handler = command.NewApplyChunkHandler(r.chunks, r.claimed, r.rows, r.outbox, func() time.Time { return at },
		func() inbox.ID { r.nextID++; return inbox.ID(fmt.Sprintf("0190d000-0000-7000-8000-%012d", r.nextID)) },
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	return r
}

func (r *applyRig) apply(t *testing.T, kind bulkimport.Kind, f bulkimport.ChunkFacts) error {
	t.Helper()
	f.Kind = kind
	if f.ImportID == uuid.Nil {
		f.ImportID = importID
	}
	if f.ChunkID == uuid.Nil {
		f.ChunkID = uuid.New()
	}
	f.ActorMembershipID = actor
	return r.handler.Handle(t.Context(), command.ApplyChunk{TenantID: tenantA, Kind: kind, Facts: f})
}

// rowOf answers the one row of the key, whatever its status.
func (r *applyRig) rowOf(t *testing.T, kind, key string) *inbox.Row {
	t.Helper()
	rows, err := r.rows.ListByFilter(t.Context(), tenantA, inbox.Filter{Kinds: []string{kind}}, pagination.Cursor{}, 1000)
	require.NoError(t, err)
	var got []*inbox.Row
	for _, row := range rows {
		if row.SourceKey() == key {
			got = append(got, row)
		}
	}
	require.Len(t, got, 1, "rows of %s/%s", kind, key)
	return got[0]
}

func held(key, payload string, reasons ...bulkimport.Reason) bulkimport.Held {
	if reasons == nil {
		reasons = []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "sku", RecordID: p9Rec}}
	}
	return bulkimport.Held{SourceKey: key, Payload: json.RawMessage(payload), Reasons: reasons}
}

func (r *applyRig) seedOpen(t *testing.T, id inbox.ID, kind, key, payload string, waiting *inbox.Ref) *inbox.Row {
	t.Helper()
	sum := sha256.Sum256([]byte(payload))
	reasons := []inbox.Reason{{Code: bulkimport.CodeClashesWith, Field: "sku", RecordID: p9Rec}}
	if waiting != nil {
		reasons = []inbox.Reason{{Code: bulkimport.CodeWaitingFor, Field: "product_key", Ref: waiting}}
	}
	row, err := inbox.NewRow(inbox.NewRowInput{ID: id, TenantID: tenantA, ImportID: importID.String(), Kind: kind, SourceKey: key,
		Payload: []byte(payload), Fingerprint: sum[:], Reasons: reasons, WaitingFor: waiting,
		Actor: importlog.Actor{MembershipID: membership.ID(actor.String())}, Now: at})
	require.NoError(t, err)
	_, err = r.rows.AddMany(t.Context(), row)
	require.NoError(t, err)
	return row
}

func TestApplyChunk_ClaimResolvesOpenRows(t *testing.T) {
	t.Parallel()
	r := newApplyRig(t)
	r.seedOpen(t, p9Row, "products", "P9", `{"source_key":"P9","sku":"NEM500"}`, nil)
	r.seedOpen(t, b1Row, "products", "P1", `{"source_key":"P1","sku":"X"}`, nil)

	require.NoError(t, r.apply(t, bulkimport.KindProducts, bulkimport.ChunkFacts{Created: 2, Claims: []bulkimport.Claim{
		{SourceKey: "P9", RecordID: p9Rec},
		{SourceKey: "P1", RecordID: b1Rec, Incomplete: true},
		{SourceKey: "P5", RecordID: "0190e000-0000-7000-8000-000000000005"},
	}}))

	p9 := r.rowOf(t, "products", "P9")
	require.Equal(t, inbox.StatusResolved, p9.Status())
	require.Equal(t, p9Rec, p9.RecordID())
	require.Equal(t, inbox.LandedCreated, p9.ResolvedState())
	p1 := r.rowOf(t, "products", "P1")
	require.Equal(t, inbox.LandedIncomplete, p1.ResolvedState())
	require.Equal(t, b1Rec, p1.RecordID())
	require.Len(t, r.claimed.keys, 3, "every claimed key joined the read model")
}

func TestApplyChunk_HoldAfterClaimResolves(t *testing.T) {
	t.Parallel()
	r := newApplyRig(t)
	require.NoError(t, r.apply(t, bulkimport.KindProducts, bulkimport.ChunkFacts{Created: 1,
		Claims: []bulkimport.Claim{{SourceKey: "P9", RecordID: p9Rec}}}))

	require.NoError(t, r.apply(t, bulkimport.KindProducts, bulkimport.ChunkFacts{Failed: 1,
		Holds: []bulkimport.Held{held("P9", `{"source_key":"P9","sku":"NEM500"}`)}}))

	row := r.rowOf(t, "products", "P9")
	require.Equal(t, inbox.StatusResolved, row.Status(), "no orphan open row under a claimed key")
	require.Equal(t, inbox.LandedAlreadyThere, row.ResolvedState())
	require.Equal(t, p9Rec, row.RecordID())
}

func TestApplyChunk_ClaimAfterHoldResolves(t *testing.T) {
	t.Parallel()
	r := newApplyRig(t)
	require.NoError(t, r.apply(t, bulkimport.KindProducts, bulkimport.ChunkFacts{Failed: 1,
		Holds: []bulkimport.Held{held("P9", `{"source_key":"P9","sku":"NEM500"}`)}}))
	require.Equal(t, inbox.StatusOpen, r.rowOf(t, "products", "P9").Status())

	require.NoError(t, r.apply(t, bulkimport.KindProducts, bulkimport.ChunkFacts{Created: 1,
		Claims: []bulkimport.Claim{{SourceKey: "P9", RecordID: p9Rec}}}))

	row := r.rowOf(t, "products", "P9")
	require.Equal(t, inbox.StatusResolved, row.Status())
	require.Equal(t, inbox.LandedCreated, row.ResolvedState())
	require.Equal(t, p9Rec, row.RecordID())
}

func TestApplyChunk_HoldRefreshesItsOpenTwin(t *testing.T) {
	t.Parallel()
	r := newApplyRig(t)
	payload := `{"source_key":"B1","product_key":"P9"}`
	parent := &bulkimport.Ref{Kind: bulkimport.KindProducts, SourceKey: "P9"}
	first := bulkimport.Held{SourceKey: "B1", Payload: json.RawMessage(payload), WaitingFor: parent,
		Reasons: []bulkimport.Reason{{Code: bulkimport.CodeWaitingFor, Field: "product_key", Ref: parent}}}
	require.NoError(t, r.apply(t, bulkimport.KindBatches, bulkimport.ChunkFacts{Failed: 1, Holds: []bulkimport.Held{first}}))

	secondImport := uuid.MustParse("0190b000-0000-7000-8000-000000000002")
	clash := bulkimport.Held{SourceKey: "B1", Payload: json.RawMessage(`{ "product_key":"P9", "source_key":"B1" }`),
		Reasons: []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "batch_number", RecordID: b1Rec}}}
	require.NoError(t, r.apply(t, bulkimport.KindBatches, bulkimport.ChunkFacts{ImportID: secondImport, Failed: 1, Holds: []bulkimport.Held{clash}}))

	row := r.rowOf(t, "batches", "B1") // exactly one row of the key
	require.Equal(t, inbox.StatusOpen, row.Status())
	require.Equal(t, bulkimport.CodeClashesWith, row.Reasons()[0].Code)
	require.Nil(t, row.WaitingFor())
	require.Equal(t, importID.String(), row.ImportID(), "the import that first held it still counts it")
	require.Equal(t, secondImport.String(), row.LastImportID())
	require.Equal(t, 1, row.Version())
}

func TestApplyChunk_RetriedStillToFixUpdatesOnlyAtItsVersion(t *testing.T) {
	t.Parallel()
	r := newApplyRig(t)
	r.seedOpen(t, p9Row, "products", "P9", `{"source_key":"P9","sku":"NEM500"}`, nil)
	r.seedOpen(t, b1Row, "products", "P1", `{"source_key":"P1","sku":"NEM500"}`, nil)
	again := []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "name", RecordID: p9Rec}}

	require.NoError(t, r.apply(t, bulkimport.KindProducts, bulkimport.ChunkFacts{Retry: true, Retried: []bulkimport.RetriedRow{
		{RowID: uuid.MustParse(p9Row.String()), Version: 0, State: bulkimport.StateToFix, Reasons: again},
		{RowID: uuid.MustParse(b1Row.String()), Version: 3, State: bulkimport.StateToFix, Reasons: again},
	}}))

	require.Equal(t, "name", r.rowOf(t, "products", "P9").Reasons()[0].Field, "read at version 0, still at 0: updated")
	stale := r.rowOf(t, "products", "P1")
	require.Equal(t, "sku", stale.Reasons()[0].Field, "a later edit or dismissal won: left as it is")
	require.Zero(t, stale.Version())
}

func TestApplyChunk_RedeliveryIsANoOp(t *testing.T) {
	t.Parallel()
	r := newApplyRig(t)
	chunk := uuid.New()
	facts := bulkimport.ChunkFacts{ChunkID: chunk, Failed: 1, Created: 1,
		Claims: []bulkimport.Claim{{SourceKey: "P1", RecordID: b1Rec}},
		Holds:  []bulkimport.Held{held("P9", `{"source_key":"P9","sku":"NEM500"}`)}}
	require.NoError(t, r.apply(t, bulkimport.KindProducts, facts))
	// the import log records the chunk in the same transaction as the apply
	added, err := r.chunks.Add(t.Context(), tenantA, importlog.ID(importID.String()), importlog.Chunk{ID: chunk.String()})
	require.NoError(t, err)
	require.True(t, added)
	require.Equal(t, 1, r.rows.Len())

	// the redelivery names a key the first delivery did not: a no-op applies none of it
	facts.Holds = append(facts.Holds, held("P7", `{"source_key":"P7","sku":"Z"}`))
	require.NoError(t, r.apply(t, bulkimport.KindProducts, facts))
	require.Equal(t, 1, r.rows.Len())
	require.Empty(t, r.outbox.events)
}

func TestApplyChunk_RetryReleasesChildrenOfCascadeKindsInGroupsOf500(t *testing.T) {
	t.Parallel()
	r := newApplyRig(t)
	parent := &inbox.Ref{Kind: "products", SourceKey: "P9"}
	for i := range 1200 {
		key := fmt.Sprintf("B%04d", i)
		r.seedOpen(t, inbox.ID(fmt.Sprintf("0190d100-0000-7000-8000-%012d", i)), "batches", key,
			fmt.Sprintf(`{"source_key":%q,"product_key":"P9"}`, key), parent)
	}
	r.seedOpen(t, inbox.ID("0190d200-0000-7000-8000-000000000001"), "customer_accounts", "C1", `{"source_key":"C1"}`, parent)

	facts := bulkimport.ChunkFacts{Retry: true, Created: 1, CascadeKinds: []bulkimport.Kind{bulkimport.KindBatches},
		Claims: []bulkimport.Claim{{SourceKey: "P9", RecordID: p9Rec}}}
	require.NoError(t, r.apply(t, bulkimport.KindProducts, facts))

	require.Len(t, r.outbox.events, 3)
	sizes, releases := []int{}, map[uuid.UUID]bool{}
	for _, e := range r.outbox.events {
		ev, ok := e.(integrationevents.HeldRowsReleasedV1)
		require.True(t, ok)
		require.Equal(t, "batches", ev.Kind, "customer_accounts is not a cascade kind")
		require.Equal(t, importID, ev.ImportID)
		require.Equal(t, []string{"batches"}, ev.CascadeKinds)
		require.Equal(t, actor, ev.Actor.MembershipID)
		require.Equal(t, uuid.MustParse(tenantA.String()), ev.TenantIDClaim)
		sizes = append(sizes, len(ev.Rows))
		releases[ev.ReleaseID] = true
		for _, row := range ev.Rows {
			require.NotEmpty(t, row.Payload)
			require.Equal(t, int64(0), row.Version)
		}
	}
	require.Equal(t, []int{500, 500, 200}, sizes)
	require.Len(t, releases, 3, "each group has its own release id")
}

func TestApplyChunk_FreshCommitReleasesNothing(t *testing.T) {
	t.Parallel()
	r := newApplyRig(t)
	parent := &inbox.Ref{Kind: "products", SourceKey: "P9"}
	r.seedOpen(t, b1Row, "batches", "B1", `{"source_key":"B1","product_key":"P9"}`, parent)

	// D3: waiting rows cascade only on retry; a commit that lands their parent resolves nothing else
	require.NoError(t, r.apply(t, bulkimport.KindProducts, bulkimport.ChunkFacts{Created: 1,
		CascadeKinds: []bulkimport.Kind{bulkimport.KindBatches}, Claims: []bulkimport.Claim{{SourceKey: "P9", RecordID: p9Rec}}}))
	require.Empty(t, r.outbox.events)
	require.Equal(t, inbox.StatusOpen, r.rowOf(t, "batches", "B1").Status())
}

func TestApplyChunk_AUsersChunkHasNothingToProject(t *testing.T) {
	t.Parallel()
	r := newApplyRig(t)
	require.NoError(t, r.apply(t, bulkimport.KindUsers, bulkimport.ChunkFacts{Created: 3}))
	require.Zero(t, r.rows.Len())
}

func TestApplyChunk_AClaimWithoutAKeyIsMalformed(t *testing.T) {
	t.Parallel()
	r := newApplyRig(t)
	err := r.apply(t, bulkimport.KindProducts, bulkimport.ChunkFacts{Created: 1, Claims: []bulkimport.Claim{{RecordID: p9Rec}}})
	require.ErrorIs(t, err, command.ErrMalformedChunk)
}
