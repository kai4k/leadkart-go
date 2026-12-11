//go:build integration

// SQL-CONTRACT COVERAGE for this file (ADR 0081, Task 11): the Import inbox's retry and dismissal
// against real Postgres under RLS, through the shipped RetryRow and DismissRow commands, the LandRows
// command a kind's handler claims through, and the inbox repository: a claim of an incomplete row
// resolves it incomplete, the retried row is resolved once (by its kind's claim, pre-flight H7), a
// fixed parent lands its waiting children in the same transaction, an edit that repeats another open
// row is ErrOpenTwin (the open-twin index), and the children of a row read in every status.
//
// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn
//   timeouts + package-level `task ci:test:int -timeout=15m` bound execution.
//
// arch-test:no-synctest — real Postgres round trips; virtual time cannot model them.
//
// arch-test:parallel-safe — every test mints FRESH tenant and import ids and every table is
// RLS-scoped, so tests are isolated by tenant.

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
	"github.com/leadkart/leadkart-go/internal/imports/adapters"
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

// claimingLander lands every row as its kind's handler does on a commit that creates it: it claims
// the row's key through the shipped LandRows command in the caller's transaction (which resolves the
// open inbox rows of the key) and answers created.
type claimingLander struct {
	r     *ledgerRig
	calls map[bulkimport.Kind]int
	// race, when set, is the kind whose landings claim a key of their own and then meet another
	// transaction's key (bulkimport.ErrConflict), as a kind's handler does on a race.
	race bulkimport.Kind
}

func (l claimingLander) Land(ctx context.Context, in command.LandRows) ([]bulkimport.Landed, error) {
	l.calls[in.Kind]++
	if in.Kind == l.race {
		if _, err := l.r.land.Handle(ctx, command.LandRowsCommand{TenantID: l.r.tid, ImportID: in.ImportID.String(), Kind: in.Kind,
			Actor: l.r.actor, Claims: map[string]string{"RACED": uuid.NewString()}}); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("land %s: %w", in.Kind, bulkimport.ErrConflict)
	}
	claims := map[string]string{}
	out := make([]bulkimport.Landed, len(in.Payloads))
	for i, p := range in.Payloads {
		var row struct {
			Key string `json:"source_key"`
		}
		if err := json.Unmarshal(p, &row); err != nil {
			return nil, err
		}
		id := uuid.NewString()
		claims[row.Key] = id
		out[i] = bulkimport.Landed{Index: i, SourceKey: row.Key, State: bulkimport.StateCreated, ID: id}
	}
	_, err := l.r.land.Handle(ctx, command.LandRowsCommand{TenantID: l.r.tid, ImportID: in.ImportID.String(), Kind: in.Kind,
		Actor: l.r.actor, Claims: claims})
	return out, err
}

func newRetryRig(t *testing.T) (*ledgerRig, command.RetryRowHandler, claimingLander) {
	t.Helper()
	return newRetryRigRacing(t, "")
}

// newRetryRigRacing is newRetryRig whose landings of race meet a race.
func newRetryRigRacing(t *testing.T, race bulkimport.Kind) (*ledgerRig, command.RetryRowHandler, claimingLander) {
	t.Helper()
	r := newLedgerRig(t)
	lander := claimingLander{r: r, calls: map[bulkimport.Kind]int{}, race: race}
	landers := map[bulkimport.Kind]command.RowLander{}
	for _, k := range bulkimport.Kinds() {
		if k.LandsPerRow() {
			landers[k] = lander
		}
	}
	p := importsPool(t)
	retry := command.NewRetryRowHandler(r.tx, r.rows, adapters.NewImportLogRepository(p, r.tx), landers,
		func() time.Time { return t0.Add(time.Hour) })
	return r, retry, lander
}

func everyKind(bulkimport.Kind) bool { return true }

func waitingFor(key string, parent bulkimport.Ref) bulkimport.Held {
	h := held(key, `{"source_key":"`+key+`"}`, bulkimport.Reason{Code: bulkimport.CodeWaitingFor, Field: "product_key", Ref: &parent})
	h.WaitingFor = &parent
	return h
}

// Pre-flight H7: the kind's own claim resolves the retried row (created), and the retry never resolves
// it a second time: one change, one version step, no ErrClosed.
func TestRetryRow_ResolvedOnceByTheClaim(t *testing.T) {
	t.Parallel()
	r, retry, _ := newRetryRig(t)
	imp := uuid.NewString()
	r.holdRows(t, imp, bulkimport.KindProducts, held("P9", `{"source_key":"P9","name":""}`))
	row := r.open(t, bulkimport.KindProducts, "P9")[0]

	_, err := retry.Handle(t.Context(), command.RetryRow{TenantID: r.tid, Actor: r.actor, May: everyKind,
		RowID: row.ID(), Version: int64(row.Version())})
	require.NoError(t, err)
	got, err := r.rows.GetByID(t.Context(), r.tid, row.ID())
	require.NoError(t, err)
	require.Equal(t, inbox.StatusResolved, got.Status())
	require.Equal(t, inbox.LandedCreated, got.ResolvedState())
	require.Equal(t, row.Version()+1, got.Version(), "the claim's one change")
	require.Equal(t, imp, r.knownKeys(t, bulkimport.KindProducts, "P9")["P9"].ImportID, "the key is the holding import's")
}

// A fixed parent lands the rows waiting for it in the same transaction: the edited product resolves,
// then its two batches of two imports land (one landing per import) and resolve; a batch waiting for
// another product keeps waiting.
func TestRetryRow_FixedParentUnlocksItsWaitingChildrenInPostgres(t *testing.T) {
	t.Parallel()
	r, retry, lander := newRetryRig(t)
	impP, impB1, impB2 := uuid.NewString(), uuid.NewString(), uuid.NewString()
	r.holdRows(t, impP, bulkimport.KindProducts, held("P9", `{"source_key":"P9","name":""}`))
	parent := bulkimport.Ref{Kind: bulkimport.KindProducts, SourceKey: "P9"}
	r.holdRows(t, impB1, bulkimport.KindBatches, waitingFor("B1", parent),
		waitingFor("B3", bulkimport.Ref{Kind: bulkimport.KindProducts, SourceKey: "P8"}))
	r.holdRows(t, impB2, bulkimport.KindBatches, waitingFor("B2", parent))
	row := r.open(t, bulkimport.KindProducts, "P9")[0]

	edited := json.RawMessage(`{"source_key":"P9","name":"NEMOCIN 500"}`)
	out, err := retry.Handle(t.Context(), command.RetryRow{TenantID: r.tid, Actor: r.actor, May: everyKind,
		RowID: row.ID(), Version: int64(row.Version()), Payload: &edited})
	require.NoError(t, err)
	require.Empty(t, out.LeftOpen)

	got, err := r.rows.GetByID(t.Context(), r.tid, row.ID())
	require.NoError(t, err)
	require.Equal(t, inbox.StatusResolved, got.Status())
	require.JSONEq(t, string(edited), string(got.Payload()))
	require.Empty(t, r.open(t, bulkimport.KindBatches, "B1", "B2"))
	require.Len(t, r.open(t, bulkimport.KindBatches, "B3"), 1)
	require.Equal(t, 2, lander.calls[bulkimport.KindBatches], "one landing per import")

	p9 := inbox.Ref{Kind: "products", SourceKey: "P9"}
	children, err := r.rows.ListWaitingOn(t.Context(), r.tid, p9, []string{"batches"}, 100)
	require.NoError(t, err)
	require.Len(t, children, 2, "the children read in every status")
	first, err := r.rows.ListWaitingOn(t.Context(), r.tid, p9, []string{"batches"}, 1)
	require.NoError(t, err)
	require.Equal(t, children[:1], first, "at most limit, oldest first")
	total, err := r.rows.CountWaitingOn(t.Context(), r.tid, p9, []string{"batches"})
	require.NoError(t, err)
	require.Equal(t, 2, total)
	none, err := r.rows.CountWaitingOn(t.Context(), r.tid, p9, []string{"opening_bills"})
	require.NoError(t, err)
	require.Zero(t, none, "only the kinds asked")
	for _, c := range children {
		require.Equal(t, inbox.StatusResolved, c.Status())
	}
}

// An edit that makes the row the same as another open row of the inbox (same kind, key and payload)
// is refused by the open-twin index as inbox.ErrOpenTwin, never a 500.
func TestInbox_AnEditRepeatingAnOpenRowIsErrOpenTwin(t *testing.T) {
	t.Parallel()
	r, retry, _ := newRetryRig(t)
	imp := uuid.NewString()
	r.holdRows(t, imp, bulkimport.KindSuppliers, held("S1", `{"source_key":"S1","name":"Acme"}`), held("S1", `{"source_key":"S1","name":"Acme Labs"}`))
	open := r.open(t, bulkimport.KindSuppliers, "S1")
	require.Len(t, open, 2)
	row, twin := open[0], open[1]
	edited := json.RawMessage(twin.Payload())
	_, err := retry.Handle(t.Context(), command.RetryRow{TenantID: r.tid, Actor: r.actor, May: everyKind,
		RowID: row.ID(), Version: int64(row.Version()), Payload: &edited})
	require.ErrorIs(t, err, inbox.ErrOpenTwin)
	te, ok := errors.AsType[*inbox.OpenTwinError](err)
	require.True(t, ok, "%v", err)
	require.Equal(t, twin.ID(), te.TwinID, "the answer names the open row the edit repeats")
	require.Len(t, r.open(t, bulkimport.KindSuppliers, "S1"), 2, "nothing kept")
}

// A kind's claim of an incomplete row resolves its inbox row incomplete, not created.
func TestLandRows_AnIncompleteClaimResolvesIncomplete(t *testing.T) {
	t.Parallel()
	r := newLedgerRig(t)
	r.holdRows(t, uuid.NewString(), bulkimport.KindSuppliers, held("S2", `{"source_key":"S2","name":"Acme"}`))
	row := r.open(t, bulkimport.KindSuppliers, "S2")[0]
	require.NoError(t, r.inTx(t, func(ctx context.Context) error {
		_, err := r.land.Handle(ctx, command.LandRowsCommand{TenantID: r.tid, ImportID: uuid.NewString(), Kind: bulkimport.KindSuppliers,
			Actor: r.actor, Claims: map[string]string{"S2": uuid.NewString()}, Incomplete: map[string]bool{"S2": true}})
		return err
	}))
	got, err := r.rows.GetByID(t.Context(), r.tid, row.ID())
	require.NoError(t, err)
	require.Equal(t, inbox.LandedIncomplete, got.ResolvedState())
}

// I1 (pre-flight H7's re-read) in Postgres: a row held without a key because its key held U+0000 (the
// hold strips it from the payload) lands under the payload's key; that key's claim never names the
// keyless row, so the retry resolves it. A second retry is refused, so the log moves once.
func TestRetryRow_AKeylessRowResolvesWhenItsPayloadKeyLandsInPostgres(t *testing.T) {
	t.Parallel()
	r, retry, lander := newRetryRig(t)
	r.holdRows(t, uuid.NewString(), bulkimport.KindProducts,
		held("K\x00", `{"source_key":"K\u0000","name":"Key Co"}`, bulkimport.Reason{Code: bulkimport.CodeInvalidCharacters, Field: bulkimport.FieldSourceKey}))
	open := r.open(t, bulkimport.KindProducts, "")
	require.Len(t, open, 1)
	row := open[0]
	require.JSONEq(t, `{"source_key":"K","name":"Key Co"}`, string(row.Payload()))

	_, err := retry.Handle(t.Context(), command.RetryRow{TenantID: r.tid, Actor: r.actor, May: everyKind, RowID: row.ID(), Version: int64(row.Version())})
	require.NoError(t, err)
	got, err := r.rows.GetByID(t.Context(), r.tid, row.ID())
	require.NoError(t, err)
	require.Equal(t, inbox.StatusResolved, got.Status())
	require.Equal(t, inbox.LandedCreated, got.ResolvedState())
	require.Equal(t, r.knownKeys(t, bulkimport.KindProducts, "K")["K"].RecordID, got.RecordID())

	_, err = retry.Handle(t.Context(), command.RetryRow{TenantID: r.tid, Actor: r.actor, May: everyKind, RowID: row.ID(), Version: int64(got.Version())})
	require.ErrorIs(t, err, inbox.ErrClosed)
	require.Equal(t, 1, lander.calls[bulkimport.KindProducts])
}

// M2 in Postgres: a race on a child chunk rolls that chunk back to its savepoint (its claim with it)
// and leaves its rows open; the parent's fix commits.
func TestRetryRow_AChildRaceRollsBackOnlyItsChunk(t *testing.T) {
	t.Parallel()
	r, retry, _ := newRetryRigRacing(t, bulkimport.KindBatches)
	imp := uuid.NewString()
	r.holdRows(t, imp, bulkimport.KindProducts, held("P9", `{"source_key":"P9","name":""}`))
	r.holdRows(t, imp, bulkimport.KindBatches, waitingFor("B1", bulkimport.Ref{Kind: bulkimport.KindProducts, SourceKey: "P9"}))
	row := r.open(t, bulkimport.KindProducts, "P9")[0]
	child := r.open(t, bulkimport.KindBatches, "B1")[0]

	out, err := retry.Handle(t.Context(), command.RetryRow{TenantID: r.tid, Actor: r.actor, May: everyKind, RowID: row.ID(), Version: int64(row.Version())})
	require.NoError(t, err)
	require.Equal(t, []inbox.ID{child.ID()}, out.LeftOpen)
	got, err := r.rows.GetByID(t.Context(), r.tid, row.ID())
	require.NoError(t, err)
	require.Equal(t, inbox.StatusResolved, got.Status(), "the parent's fix commits")
	require.Contains(t, r.knownKeys(t, bulkimport.KindProducts, "P9"), "P9")
	still, err := r.rows.GetByID(t.Context(), r.tid, child.ID())
	require.NoError(t, err)
	require.Equal(t, inbox.StatusOpen, still.Status())
	require.Equal(t, child.Version(), still.Version(), "the child is untouched")
	require.Empty(t, r.knownKeys(t, bulkimport.KindBatches, "RACED"), "the raced chunk's own claim rolled back")
}

// M1 in Postgres: fixing a supplier lands the product waiting for it and the batch waiting for that.
func TestRetryRow_AFixedRootUnlocksTheWholeChainInPostgres(t *testing.T) {
	t.Parallel()
	r, retry, _ := newRetryRig(t)
	imp := uuid.NewString()
	r.holdRows(t, imp, bulkimport.KindSuppliers, held("S1", `{"source_key":"S1","name":"Medisun"}`))
	r.holdRows(t, imp, bulkimport.KindProducts, waitingFor("P7", bulkimport.Ref{Kind: bulkimport.KindSuppliers, SourceKey: "S1"}))
	r.holdRows(t, imp, bulkimport.KindBatches, waitingFor("B7", bulkimport.Ref{Kind: bulkimport.KindProducts, SourceKey: "P7"}))
	root := r.open(t, bulkimport.KindSuppliers, "S1")[0]

	_, err := retry.Handle(t.Context(), command.RetryRow{TenantID: r.tid, Actor: r.actor, May: everyKind, RowID: root.ID(), Version: int64(root.Version())})
	require.NoError(t, err)
	require.Empty(t, r.open(t, bulkimport.KindSuppliers, "S1"))
	require.Empty(t, r.open(t, bulkimport.KindProducts, "P7"))
	require.Empty(t, r.open(t, bulkimport.KindBatches, "B7"))
}
