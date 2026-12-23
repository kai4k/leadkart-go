package command_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/humantext"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
	"github.com/leadkart/leadkart-go/internal/imports/app/command/commandtest"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog/importlogtest"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox/inboxtest"
	"github.com/leadkart/leadkart-go/internal/imports/integrationevents"
	"github.com/stretchr/testify/require"
	"io"
	"log/slog"
	"testing"
	"time"
)

// The inbox projection over the in-memory fakes: claims, holds, retried rows and the cascade, each
// order of delivery. The real statements, in a real transaction, are pinned by
// internal/imports/adapters' projection integration tests.

type applyRig struct {
	rows    *inboxtest.FakeRepository
	chunks  *importlogtest.FakeChunkLedger
	claimed *commandtest.FakeClaimedKeys
	outbox  *commandtest.FakeOutbox
	handler command.ApplyChunkHandler
}

func newApplyRig(t *testing.T) *applyRig {
	t.Helper()
	r := &applyRig{rows: inboxtest.NewFakeRepository(), claimed: commandtest.NewFakeClaimedKeys(), outbox: &commandtest.FakeOutbox{}}
	r.chunks = importlogtest.NewFakeRepository().Chunks()
	r.handler = command.NewApplyChunkHandler(r.chunks, r.claimed, r.rows, r.outbox, func() time.Time { return at },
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
	_, err := r.handler.Handle(t.Context(), command.ApplyChunk{TenantID: tenantA, Kind: kind, Facts: f})
	return err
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
		Actor: importlog.Actor{MembershipID: memberid.ID(actor.String())}, Now: at})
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
	require.Len(t, r.claimed.Keys, 3, "every claimed key joined the read model")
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
	require.Empty(t, r.outbox.Events)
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

	require.Len(t, r.outbox.Events, 3)
	sizes, releases := []int{}, map[uuid.UUID]bool{}
	for _, e := range r.outbox.Events {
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
	require.Empty(t, r.outbox.Events)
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

// racingRows runs after fires once, right after the first ListOpenTwins answered: the window between
// the unlocked read of a hold's twin and the lock on it.
type racingRows struct {
	*inboxtest.FakeRepository
	after func()
}

func (r *racingRows) ListOpenTwins(ctx context.Context, tenantID tenancy.ID, rows []*inbox.Row) ([]*inbox.Row, error) {
	twins, err := r.FakeRepository.ListOpenTwins(ctx, tenantID, rows)
	if f := r.after; f != nil && len(twins) > 0 {
		r.after = nil
		f()
	}
	return twins, err
}

func (r *applyRig) racing(after func()) {
	rr := &racingRows{FakeRepository: r.rows, after: after}
	r.handler = command.NewApplyChunkHandler(r.chunks, r.claimed, rr, r.outbox, func() time.Time { return at },
		slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func (r *applyRig) openRowsOf(t *testing.T, kind, key string) []*inbox.Row {
	t.Helper()
	rows, err := r.rows.ListByFilter(t.Context(), tenantA, inbox.Filter{Kinds: []string{kind}}, pagination.Cursor{}, 1000)
	require.NoError(t, err)
	var out []*inbox.Row
	for _, row := range rows {
		if row.SourceKey() == key && row.Status() == inbox.StatusOpen {
			out = append(out, row)
		}
	}
	return out
}

// R-2: a hold whose twin a user dismissed between the read and the lock still reaches the inbox, as
// an open row of its own.
func TestApplyChunk_AHoldWhoseTwinWasDismissedMeanwhileStillArrives(t *testing.T) {
	t.Parallel()
	r := newApplyRig(t)
	r.seedOpen(t, p9Row, "products", "P9", `{"sku":"NEM500","source_key":"P9"}`, nil)
	r.racing(func() {
		require.NoError(t, r.rows.UpdateByID(t.Context(), tenantA, p9Row, func(row *inbox.Row) (bool, error) {
			return true, row.Dismiss("duplicate", importlog.Actor{MembershipID: memberid.ID(actor.String())}, at)
		}))
	})

	require.NoError(t, r.apply(t, bulkimport.KindProducts, bulkimport.ChunkFacts{Failed: 1,
		Holds: []bulkimport.Held{held("P9", `{"sku":"NEM500","source_key":"P9"}`)}}))

	open := r.openRowsOf(t, "products", "P9")
	require.Len(t, open, 1, "the hold is an open row again")
	require.NotEqual(t, p9Row, open[0].ID())
}

// An edit that changed the twin's payload meanwhile makes it a different row: the hold neither
// overwrites its reasons nor is lost.
func TestApplyChunk_AHoldWhoseTwinWasEditedMeanwhileIsAddedAlone(t *testing.T) {
	t.Parallel()
	r := newApplyRig(t)
	r.seedOpen(t, p9Row, "products", "P9", `{"sku":"NEM500","source_key":"P9"}`, nil)
	r.racing(func() {
		edited := `{"sku":"NEM501","source_key":"P9"}`
		sum := sha256.Sum256([]byte(edited))
		require.NoError(t, r.rows.UpdateByID(t.Context(), tenantA, p9Row, func(row *inbox.Row) (bool, error) {
			return true, row.Edit([]byte(edited), sum[:], "P9", importlog.Actor{MembershipID: memberid.ID(actor.String())}, at)
		}))
	})

	require.NoError(t, r.apply(t, bulkimport.KindProducts, bulkimport.ChunkFacts{Failed: 1,
		Holds: []bulkimport.Held{held("P9", `{"sku":"NEM500","source_key":"P9"}`, bulkimport.Reason{Code: "invalid", Field: "mrp"})}}))

	open := r.openRowsOf(t, "products", "P9")
	require.Len(t, open, 2)
	for _, row := range open {
		if row.ID() == p9Row {
			require.Equal(t, p9Rec, row.Reasons()[0].RecordID, "the edited row keeps the reasons it had")
		}
	}
}

// A claim whose record is no UUID is refused whole at once (non-retryable), never retried as an
// infrastructure error.
func TestApplyChunk_AClaimWithoutAUUIDRecordIsMalformed(t *testing.T) {
	t.Parallel()
	r := newApplyRig(t)
	err := r.apply(t, bulkimport.KindProducts, bulkimport.ChunkFacts{Created: 1, Claims: claim("P9", "not-a-uuid")})
	require.ErrorIs(t, err, command.ErrMalformedChunk)
	require.Empty(t, r.claimed.Keys)
}

// ADR 0067: the apply is idempotent without the chunk ledger too: a chunk applied twice (the ledger
// row lost) holds each row once, resolved rows included.
func TestApplyChunk_AppliedTwiceHoldsEachRowOnce(t *testing.T) {
	t.Parallel()
	r := newApplyRig(t)
	require.NoError(t, r.apply(t, bulkimport.KindProducts, bulkimport.ChunkFacts{Created: 1, Claims: claim("P9", p9Rec)}))
	f := bulkimport.ChunkFacts{ChunkID: uuid.New(), Failed: 2, Holds: []bulkimport.Held{
		held("P9", `{"sku":"NEM500","source_key":"P9"}`), held("P7", `{"source_key":"P7"}`)}}
	require.NoError(t, r.apply(t, bulkimport.KindProducts, f))
	require.NoError(t, r.apply(t, bulkimport.KindProducts, f))

	require.Equal(t, 2, r.rows.Len(), "P9 (already there) and P7, once each")
	require.Equal(t, inbox.LandedAlreadyThere, r.rowOf(t, "products", "P9").ResolvedState())
}

// A retry lands one of the open rows of a key; the others of that key were there already.
func TestApplyChunk_ARetryResolvesOtherOpenRowsOfItsKeyAlreadyThere(t *testing.T) {
	t.Parallel()
	r := newApplyRig(t)
	r.seedOpen(t, p9Row, "products", "P9", `{"sku":"NEM500","source_key":"P9"}`, nil)
	r.seedOpen(t, b1Row, "products", "P9", `{"sku":"NEM600","source_key":"P9"}`, nil)

	require.NoError(t, r.apply(t, bulkimport.KindProducts, bulkimport.ChunkFacts{Retry: true, Created: 1,
		Claims:  claim("P9", p9Rec),
		Retried: []bulkimport.RetriedRow{{RowID: uuid.MustParse(p9Row.String()), State: bulkimport.StateCreated}}}))

	got, err := r.rows.GetByID(t.Context(), tenantA, p9Row)
	require.NoError(t, err)
	require.Equal(t, inbox.LandedCreated, got.ResolvedState())
	other, err := r.rows.GetByID(t.Context(), tenantA, b1Row)
	require.NoError(t, err)
	require.Equal(t, inbox.LandedAlreadyThere, other.ResolvedState())
}

func TestFakeClaimedKeys_KeepsCompaniesApart(t *testing.T) {
	t.Parallel()
	f := commandtest.NewFakeClaimedKeys()
	require.NoError(t, f.AddMissing(t.Context(), tenantA, bulkimport.KindProducts, claim("K", p9Rec)))
	got, err := f.ListByKeys(t.Context(), tenancy.ID(uuid.NewString()), bulkimport.KindProducts, []string{"K"})
	require.NoError(t, err)
	require.Empty(t, got)
}

func claim(key, record string) []bulkimport.Claim {
	return []bulkimport.Claim{{SourceKey: key, RecordID: record}}
}

// A hold replayed from the same chunk meets its own row (the id is derived from the chunk): a row a
// person dismissed since stays dismissed, it is not added again as open.
func TestApplyChunk_AReplayedHoldLeavesADismissedRowDismissed(t *testing.T) {
	t.Parallel()
	r := newApplyRig(t)
	f := bulkimport.ChunkFacts{ChunkID: uuid.New(), Failed: 1, Holds: []bulkimport.Held{held("P9", `{"sku":"NEM500","source_key":"P9"}`)}}
	require.NoError(t, r.apply(t, bulkimport.KindProducts, f))
	row := r.rowOf(t, "products", "P9")
	require.NoError(t, r.rows.UpdateByID(t.Context(), tenantA, row.ID(), func(x *inbox.Row) (bool, error) {
		return true, x.Dismiss("duplicate", importlog.Actor{MembershipID: memberid.ID(actor.String())}, at)
	}))

	require.NoError(t, r.apply(t, bulkimport.KindProducts, f))

	require.Equal(t, inbox.StatusDismissed, r.rowOf(t, "products", "P9").Status(), "the one row, still dismissed")
}

// P-1: the chunk's answer is how many held rows are new to the inbox: a row whose open twin the inbox
// holds already refreshes it and is not new, so the import log's failed count never exceeds the inbox's.
func TestApplyChunk_AnswersTheHeldRowsNewToTheInbox(t *testing.T) {
	t.Parallel()
	r := newApplyRig(t)
	row := func(key string) bulkimport.Held {
		return bulkimport.Held{SourceKey: key, Payload: json.RawMessage(`{"source_key":"` + key + `"}`),
			Reasons: []bulkimport.Reason{{Code: bulkimport.CodeInvalid, Field: "name"}}}
	}
	handle := func(chunk uuid.UUID, rows ...bulkimport.Held) int {
		n, err := r.handler.Handle(t.Context(), command.ApplyChunk{TenantID: tenantA, Kind: bulkimport.KindSuppliers, Facts: bulkimport.ChunkFacts{
			ImportID: importID, ChunkID: chunk, Kind: bulkimport.KindSuppliers, ActorMembershipID: actor, Failed: len(rows), Holds: rows}})
		require.NoError(t, err)
		return n
	}
	require.Equal(t, 2, handle(uuid.New(), row("S1"), row("S2")))
	require.Equal(t, 1, handle(uuid.New(), row("S1"), row("S3")), "S1's open twin is refreshed, not new")
}

// A duplicate of a workbook's key stays open whatever order its key and it arrive in (the row is never the
// one whose record landed): the key landing in the same chunk, before it, or after it (a retry or the
// cascade), and the chunk delivered twice.
func TestApplyChunk_ADuplicateInWorkbookStaysOpenInEveryOrder(t *testing.T) {
	t.Parallel()
	dup := bulkimport.Held{SourceKey: "S1", Payload: json.RawMessage(`{"source_key":"S1","name":"Acme again"}`),
		Reasons: []bulkimport.Reason{{Code: bulkimport.CodeDuplicateInWorkbook, Field: bulkimport.FieldSourceKey}}}
	record := "0190e000-0000-7000-8000-0000000000a1"
	lands := bulkimport.ChunkFacts{Created: 1, Claims: []bulkimport.Claim{{SourceKey: "S1", RecordID: record}}}
	held := bulkimport.ChunkFacts{Failed: 1, Holds: []bulkimport.Held{dup}}
	both := bulkimport.ChunkFacts{ChunkID: uuid.New(), Created: 1, Failed: 1, Claims: lands.Claims, Holds: held.Holds} // one chunk id: a redelivery is the same chunk
	for _, tc := range []struct {
		name   string
		chunks []bulkimport.ChunkFacts
	}{
		{"same chunk", []bulkimport.ChunkFacts{both}},
		{"key lands first", []bulkimport.ChunkFacts{lands, held}},
		{"dup held first", []bulkimport.ChunkFacts{held, lands}},
		{"redelivered", []bulkimport.ChunkFacts{both, both}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newApplyRig(t)
			for _, f := range tc.chunks {
				require.NoError(t, r.apply(t, bulkimport.KindSuppliers, f))
			}
			row := r.rowOf(t, "suppliers", "S1")
			require.Equal(t, inbox.StatusOpen, row.Status())
			require.Equal(t, bulkimport.CodeDuplicateInWorkbook, row.Reasons()[0].Code)
		})
	}
}

// A held row that is not a duplicate resolves when its key lands, in the chunk that claims it or a later one.
func TestApplyChunk_AHeldRowOfAKeyThatLandsResolves(t *testing.T) {
	t.Parallel()
	r := newApplyRig(t)
	held := bulkimport.Held{SourceKey: "S1", Payload: json.RawMessage(`{"source_key":"S1"}`),
		Reasons: []bulkimport.Reason{{Code: bulkimport.CodeRequired, Field: "name"}}}
	record := "0190e000-0000-7000-8000-0000000000a1"
	require.NoError(t, r.apply(t, bulkimport.KindSuppliers, bulkimport.ChunkFacts{Failed: 1, Holds: []bulkimport.Held{held}}))
	require.NoError(t, r.apply(t, bulkimport.KindSuppliers, bulkimport.ChunkFacts{Created: 1, Claims: []bulkimport.Claim{{SourceKey: "S1", RecordID: record}}}))
	require.Equal(t, inbox.StatusResolved, r.rowOf(t, "suppliers", "S1").Status())
}

// The duplicate of a workbook's key held again by a re-run (the key is claimed by then) refreshes its open
// twin: it is not resolved as already there with another row's record, and no second row is added.
func TestApplyChunk_ADuplicateInWorkbookHeldAgainRefreshesItsOpenTwin(t *testing.T) {
	t.Parallel()
	r := newApplyRig(t)
	dup := bulkimport.Held{SourceKey: "S1", Payload: json.RawMessage(`{"source_key":"S1","name":"Acme again"}`),
		Reasons: []bulkimport.Reason{{Code: bulkimport.CodeDuplicateInWorkbook, Field: bulkimport.FieldSourceKey}}}
	record := "0190e000-0000-7000-8000-0000000000a1"
	require.NoError(t, r.apply(t, bulkimport.KindSuppliers, bulkimport.ChunkFacts{
		Created: 1, Failed: 1, Claims: []bulkimport.Claim{{SourceKey: "S1", RecordID: record}}, Holds: []bulkimport.Held{dup}}))
	secondImport := uuid.MustParse("0190b000-0000-7000-8000-000000000002")
	require.NoError(t, r.apply(t, bulkimport.KindSuppliers, bulkimport.ChunkFacts{ImportID: secondImport, Failed: 1, Holds: []bulkimport.Held{dup}}))

	row := r.rowOf(t, "suppliers", "S1") // exactly one row of the key
	require.Equal(t, inbox.StatusOpen, row.Status())
	require.Equal(t, secondImport.String(), row.LastImportID())
}

// The retry and dismissal of inbox rows over the in-memory fakes. A fake lander stands in for each
// kind's handler: it answers the outcome its decide gives a payload and, as the kind's ledger claim
// does, resolves the open rows of the keys it lands. The real claim inside a real transaction is
// pinned by internal/imports/adapters' inbox integration tests.

// The dismissal of inbox rows over the in-memory fakes. A row's retry is its owning module's route
// (design 2026-12-12 §4.2.3), tested there.

var (
	p9Row = inbox.ID("0190d000-0000-7000-8000-000000000009")
	b1Row = inbox.ID("0190d000-0000-7000-8000-0000000000b1")
	p9Rec = "0190e000-0000-7000-8000-000000000009"
	b1Rec = "0190e000-0000-7000-8000-0000000000b1"
)

type inboxRig struct {
	rows    *inboxtest.FakeRepository
	log     *importlogtest.FakeRepository
	uow     tenantUoW
	dismiss command.DismissRowHandler
}

// newInboxRig holds product P9 (to fix: its SKU clashes) and batch B1 waiting for products/P9, both
// held by importID; the import's log line names its file.
func newInboxRig(t *testing.T) *inboxRig {
	t.Helper()
	r := &inboxRig{rows: inboxtest.NewFakeRepository(), log: importlogtest.NewFakeRepository()}
	r.uow = tenantUoW{tenants: new([]string)}
	r.dismiss = command.NewDismissRowHandler(r.uow, r.rows, func() time.Time { return at })
	r.log.Seed(importlog.UnmarshalFromDB(tenantA, importlog.ID(importID.String()), "products", "nemo.xlsx",
		importlog.Actor{MembershipID: memberid.ID(actor.String())}, at, at, 0, 2, importlog.StatusDone))
	r.hold(t, p9Row, "products", "P9", `{"name":"NEMOCIN 500 INJ","sku":"NEM500","source_key":"P9"}`,
		[]inbox.Reason{{Code: bulkimport.CodeClashesWith, Field: "sku", RecordID: p9Rec}}, nil)
	parent := &inbox.Ref{Kind: "products", SourceKey: "P9"}
	r.hold(t, b1Row, "batches", "B1", `{"batch_number":"NB1","product_key":"P9","source_key":"B1"}`,
		[]inbox.Reason{{Code: bulkimport.CodeWaitingFor, Field: "product_key", Ref: parent}}, parent)
	return r
}

func (r *inboxRig) hold(t *testing.T, id inbox.ID, kind, key, payload string, reasons []inbox.Reason, waitingFor *inbox.Ref) {
	t.Helper()
	sum := sha256.Sum256([]byte(payload))
	row, err := inbox.NewRow(inbox.NewRowInput{ID: id, TenantID: tenantA, ImportID: importID.String(), Kind: kind, SourceKey: key,
		Payload: []byte(payload), Fingerprint: sum[:], Reasons: reasons, WaitingFor: waitingFor,
		Actor: importlog.Actor{MembershipID: memberid.ID(actor.String())}, Now: at})
	require.NoError(t, err)
	_, err = r.rows.AddMany(t.Context(), row)
	require.NoError(t, err)
}

func (r *inboxRig) row(t *testing.T, id inbox.ID) *inbox.Row {
	t.Helper()
	got, err := r.rows.GetByID(t.Context(), tenantA, id)
	require.NoError(t, err)
	return got
}

func all(bulkimport.Kind) bool { return true }

func (r *inboxRig) dismissRow(t *testing.T, id inbox.ID, reason string, may func(bulkimport.Kind) bool) error {
	t.Helper()
	return r.dismiss.Handle(t.Context(), command.DismissRow{TenantID: tenantA, Actor: bulkimport.Actor{MembershipID: actor}, May: may,
		RowID: id, Version: int64(r.row(t, id).Version()), Reason: reason})
}

func TestDismissRow_KeepsTheRowAndTurnsChildrenToParentDismissed(t *testing.T) {
	t.Parallel()
	r := newInboxRig(t)
	require.NoError(t, r.dismissRow(t, p9Row, "  Duplicate of NEMOCIN 500 ", all))

	p9 := r.row(t, p9Row)
	require.Equal(t, inbox.StatusDismissed, p9.Status())
	require.Equal(t, "Duplicate of NEMOCIN 500", p9.DismissReason())
	require.Equal(t, importlog.Actor{MembershipID: memberid.ID(actor.String())}, p9.DismissedBy())
	b1 := r.row(t, b1Row)
	require.Equal(t, inbox.StatusOpen, b1.Status())
	require.Equal(t, []inbox.Reason{{Code: inbox.CodeParentDismissed, Ref: &inbox.Ref{Kind: "products", SourceKey: "P9"}}}, b1.Reasons())
	require.ErrorIs(t, r.dismissRow(t, p9Row, "again", all), inbox.ErrClosed)
}

func TestDismissRow_Refusals(t *testing.T) {
	t.Parallel()
	r := newInboxRig(t)
	err := r.dismissRow(t, p9Row, " ", all)
	he, ok := errors.AsType[*humantext.Error](err)
	require.True(t, ok, "%v", err)
	require.Equal(t, humantext.CodeRequired, he.WireCode())
	require.ErrorIs(t, r.dismissRow(t, p9Row, "x", func(bulkimport.Kind) bool { return false }), inbox.ErrNotFound)
	err = r.dismiss.Handle(t.Context(), command.DismissRow{TenantID: tenantA, Actor: bulkimport.Actor{MembershipID: actor}, May: all,
		RowID: p9Row, Version: 9, Reason: "x"})
	require.ErrorIs(t, err, inbox.ErrVersionConflict)
	require.Equal(t, inbox.StatusOpen, r.row(t, p9Row).Status())
	require.Equal(t, bulkimport.CodeWaitingFor, r.row(t, b1Row).Reasons()[0].Code)
}
