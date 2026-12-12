//go:build integration

// SQL-CONTRACT COVERAGE for this file (ADR 0062, ADR 0081): imports.source_keys and imports.inbox_rows
// against real Postgres under RLS, through the shipped command (LandRows), query (KnownKeys) and
// repositories: keys per (company, kind), a taken key refused whole, a claim resolving the open inbox
// rows of its keys, claims before holds in a chunk, twins held once (concurrent holds included), the
// inbox lists, and the import log's per-row and retry chunks. The grants (no DELETE on either table,
// no UPDATE on the keys) are pinned by
// internal/common/pg's privilege matrix.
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
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/adapters"
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
	"github.com/leadkart/leadkart-go/internal/imports/app/query"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

// ledgerRig is the imports module's ledger side over the shared pool, for one fresh company.
type ledgerRig struct {
	tid   tenant.ID
	tx    *pg.Transactor
	rows  *adapters.InboxRepository
	land  command.LandRowsHandler
	known query.KnownKeysHandler
	actor bulkimport.Actor
}

func newLedgerRig(t *testing.T) *ledgerRig {
	t.Helper()
	p := importsPool(t)
	tx := pg.NewTransactor(p)
	keys := adapters.NewSourceKeyLedger(p, tx)
	rows := adapters.NewInboxRepository(p, tx)
	now := func() time.Time { return t0 }
	return &ledgerRig{
		tid: tenant.ID(uuid.NewString()), tx: tx, rows: rows,
		land:  command.NewLandRowsHandler(keys, rows, now, func() inbox.ID { return inbox.ID(uuid.NewString()) }),
		known: query.NewKnownKeysHandler(keys),
		actor: bulkimport.Actor{OperatorPersonID: uuid.New()},
	}
}

// inTx runs fn in one tenant transaction of the rig's company: a chunk's.
func (r *ledgerRig) inTx(t *testing.T, fn func(ctx context.Context) error) error {
	t.Helper()
	return r.tx.WithinTenantTx(t.Context(), r.tid.String(), fn)
}

func (r *ledgerRig) claimKeys(t *testing.T, importID string, kind bulkimport.Kind, ids map[string]string) error {
	t.Helper()
	return r.inTx(t, func(ctx context.Context) error {
		_, err := r.land.Handle(ctx, command.LandRowsCommand{TenantID: r.tid, ImportID: importID, Kind: kind, Actor: r.actor, Claims: ids})
		return err
	})
}

func (r *ledgerRig) holdRows(t *testing.T, importID string, kind bulkimport.Kind, rows ...bulkimport.Held) int {
	t.Helper()
	var n int
	require.NoError(t, r.inTx(t, func(ctx context.Context) error {
		var err error
		n, err = r.land.Handle(ctx, command.LandRowsCommand{TenantID: r.tid, ImportID: importID, Kind: kind, Actor: r.actor, Holds: rows})
		return err
	}))
	return n
}

func (r *ledgerRig) knownKeys(t *testing.T, kind bulkimport.Kind, keys ...string) map[string]query.KnownKey {
	t.Helper()
	got, err := r.known.Handle(t.Context(), query.KnownKeysQuery{TenantID: r.tid, Kind: kind, Keys: keys})
	require.NoError(t, err)
	return got
}

func (r *ledgerRig) open(t *testing.T, kind bulkimport.Kind, keys ...string) []*inbox.Row {
	t.Helper()
	got, err := r.rows.ListOpenByKeys(t.Context(), r.tid, string(kind), keys)
	require.NoError(t, err)
	return got
}

func held(key, payload string, reasons ...bulkimport.Reason) bulkimport.Held {
	if len(reasons) == 0 {
		reasons = []bulkimport.Reason{{Code: bulkimport.CodeInvalid, Field: "mrp"}}
	}
	return bulkimport.Held{SourceKey: key, Payload: json.RawMessage(payload), Reasons: reasons}
}

// MARG numbers items and accounts apart: product 1001 and supplier 1001 are two keys, and a lookup
// names its kind only.
func TestSourceKeyLedger_SameKeyInTwoKinds(t *testing.T) {
	t.Parallel()
	r := newLedgerRig(t)
	imp, product, supplier := uuid.NewString(), uuid.NewString(), uuid.NewString()
	require.NoError(t, r.claimKeys(t, imp, bulkimport.KindProducts, map[string]string{"1001": product}))
	require.NoError(t, r.claimKeys(t, imp, bulkimport.KindSuppliers, map[string]string{"1001": supplier}))

	require.Equal(t, map[string]query.KnownKey{"1001": {RecordID: product, ImportID: imp}}, r.knownKeys(t, bulkimport.KindProducts, "1001", "1002"))
	require.Equal(t, map[string]query.KnownKey{"1001": {RecordID: supplier, ImportID: imp}}, r.knownKeys(t, bulkimport.KindSuppliers, "1001"))
	require.Empty(t, r.knownKeys(t, bulkimport.KindBatches, "1001"))

	// another company sees none of them
	other := newLedgerRig(t)
	require.Empty(t, other.knownKeys(t, bulkimport.KindProducts, "1001"))
	require.NoError(t, other.claimKeys(t, uuid.NewString(), bulkimport.KindProducts, map[string]string{"1001": uuid.NewString()}))
}

// A key is claimed once: a second claim answers bulkimport.ErrConflict, and nothing of it is written
// (its other key included).
func TestSourceKeyLedger_ClaimOfATakenKeyIsAConflict(t *testing.T) {
	t.Parallel()
	r := newLedgerRig(t)
	first := uuid.NewString()
	require.NoError(t, r.claimKeys(t, first, bulkimport.KindProducts, map[string]string{"1001": first}))

	err := r.claimKeys(t, uuid.NewString(), bulkimport.KindProducts, map[string]string{"1000": uuid.NewString(), "1001": uuid.NewString()})
	require.ErrorIs(t, err, bulkimport.ErrConflict)
	require.Equal(t, map[string]query.KnownKey{"1001": {RecordID: first, ImportID: first}}, r.knownKeys(t, bulkimport.KindProducts, "1000", "1001"))
}

// A to-fix row whose key lands later (a re-run, or a retried row) is resolved by the claim, with the
// record it became; the row is kept.
func TestSourceKeyLedger_ClaimResolvesTheOpenInboxRow(t *testing.T) {
	t.Parallel()
	r := newLedgerRig(t)
	imp := uuid.NewString()
	require.Equal(t, 1, r.holdRows(t, imp, bulkimport.KindProducts, held("1001", `{"source_key":"1001","name":"NEMOCIN 500"}`)))
	require.Equal(t, 1, r.holdRows(t, imp, bulkimport.KindSuppliers, held("1001", `{"source_key":"1001","name":"Acme"}`)))
	row := r.open(t, bulkimport.KindProducts, "1001")[0]

	record := uuid.NewString()
	require.NoError(t, r.claimKeys(t, uuid.NewString(), bulkimport.KindProducts, map[string]string{"1001": record}))
	require.Empty(t, r.open(t, bulkimport.KindProducts, "1001"))
	got, err := r.rows.GetByID(t.Context(), r.tid, row.ID())
	require.NoError(t, err)
	require.Equal(t, inbox.StatusResolved, got.Status())
	require.Equal(t, record, got.RecordID())
	require.Equal(t, inbox.LandedCreated, got.ResolvedState())
	require.Equal(t, 1, got.Version())
	// the supplier 1001 waits on
	require.Len(t, r.open(t, bulkimport.KindSuppliers, "1001"), 1)
}

// A re-run never holds a second open row for the same row: the twin (same kind, key and payload) is
// refreshed under the new import and counts as nothing new. A different payload with the key is a
// row of its own.
func TestInbox_HoldTwiceKeepsOneOpenRow(t *testing.T) {
	t.Parallel()
	r := newLedgerRig(t)
	first, second := uuid.NewString(), uuid.NewString()
	payload := `{"source_key":"B1","batch_number":"NX01","product_key":"P9"}`
	waiting := bulkimport.Reason{Code: bulkimport.CodeWaitingFor, Ref: &bulkimport.Ref{Kind: bulkimport.KindProducts, SourceKey: "P9"}}
	row := held("B1", payload, waiting)
	row.WaitingFor = waiting.Ref
	require.Equal(t, 1, r.holdRows(t, first, bulkimport.KindBatches, row, row), "an identical row twice in a chunk is held once")

	again := held("B1", `{"product_key":"P9","source_key":"B1","batch_number":"NX01"}`, bulkimport.Reason{Code: bulkimport.CodeInvalid, Field: "mrp"})
	require.Equal(t, 0, r.holdRows(t, second, bulkimport.KindBatches, again))
	open := r.open(t, bulkimport.KindBatches, "B1")
	require.Len(t, open, 1)
	require.Equal(t, first, open[0].ImportID())
	require.Equal(t, second, open[0].LastImportID())
	require.Equal(t, []inbox.Reason{{Code: bulkimport.CodeInvalid, Field: "mrp"}}, open[0].Reasons())
	require.Nil(t, open[0].WaitingFor())
	require.JSONEq(t, payload, string(open[0].Payload()))

	require.Equal(t, 1, r.holdRows(t, second, bulkimport.KindBatches, held("B1", `{"source_key":"B1","batch_number":"NX02"}`)))
	require.Len(t, r.open(t, bulkimport.KindBatches, "B1"), 2)

	// a row whose key is the problem is held without one, the payload keeping what was sent
	require.Equal(t, 1, r.holdRows(t, second, bulkimport.KindBatches, held("", `{"source_key":"","batch_number":"NX03"}`,
		bulkimport.Reason{Code: bulkimport.CodeRequired, Field: bulkimport.FieldSourceKey})))
	require.Len(t, r.open(t, bulkimport.KindBatches, ""), 1)
}

func TestInbox_ListByKindsAndStatus(t *testing.T) {
	t.Parallel()
	r := newLedgerRig(t)
	first, second := uuid.NewString(), uuid.NewString()
	r.holdRows(t, first, bulkimport.KindProducts, held("P1", `{"source_key":"P1"}`), held("P2", `{"source_key":"P2"}`))
	r.holdRows(t, first, bulkimport.KindBatches, held("B1", `{"source_key":"B1"}`))
	r.holdRows(t, second, bulkimport.KindSuppliers, held("S1", `{"source_key":"S1"}`))
	dismissed := r.open(t, bulkimport.KindProducts, "P2")[0]
	require.NoError(t, r.rows.UpdateByID(t.Context(), r.tid, dismissed.ID(), func(row *inbox.Row) (bool, error) {
		return true, row.Dismiss("Duplicate of NEMOCIN 500", importlog.Actor{MembershipID: membership.ID(uuid.NewString())}, t0.Add(time.Minute))
	}))

	list := func(f inbox.Filter) []string {
		got, err := r.rows.ListByFilter(t.Context(), r.tid, f, pagination.Cursor{}, 50)
		require.NoError(t, err)
		keys := make([]string, 0, len(got))
		for _, row := range got {
			keys = append(keys, row.SourceKey())
		}
		return keys
	}
	require.ElementsMatch(t, []string{"P1", "P2", "B1"}, list(inbox.Filter{Kinds: []string{"products", "batches"}}))
	require.ElementsMatch(t, []string{"P1", "B1"}, list(inbox.Filter{Kinds: []string{"products", "batches"}, Status: inbox.StatusOpen}))
	require.Equal(t, []string{"P2"}, list(inbox.Filter{Status: inbox.StatusDismissed}))
	require.Equal(t, []string{"S1"}, list(inbox.Filter{ImportID: second}))
	require.Len(t, list(inbox.Filter{}), 4)

	got, err := r.rows.GetByID(t.Context(), r.tid, dismissed.ID())
	require.NoError(t, err)
	require.Equal(t, "Duplicate of NEMOCIN 500", got.DismissReason())

	// newest first, keyset paged
	page1, err := r.rows.ListByFilter(t.Context(), r.tid, inbox.Filter{}, pagination.Cursor{}, 3)
	require.NoError(t, err)
	require.Len(t, page1, 3)
	last := page1[2]
	page2, err := r.rows.ListByFilter(t.Context(), r.tid, inbox.Filter{}, pagination.Cursor{SortValue: last.CreatedAt(), ID: last.ID().String()}, 3)
	require.NoError(t, err)
	require.Len(t, page2, 1)

	// another company reads none of them
	other := newLedgerRig(t)
	none, err := other.rows.ListByFilter(t.Context(), other.tid, inbox.Filter{}, pagination.Cursor{}, 50)
	require.NoError(t, err)
	require.Empty(t, none)
	_, err = other.rows.GetByID(t.Context(), other.tid, dismissed.ID())
	require.ErrorIs(t, err, inbox.ErrNotFound)
}

func TestInbox_OpenWaitingOn(t *testing.T) {
	t.Parallel()
	r := newLedgerRig(t)
	imp := uuid.NewString()
	wait := func(key, parent string) bulkimport.Held {
		ref := &bulkimport.Ref{Kind: bulkimport.KindProducts, SourceKey: parent}
		h := held(key, `{"source_key":"`+key+`"}`, bulkimport.Reason{Code: bulkimport.CodeWaitingFor, Ref: ref})
		h.WaitingFor = ref
		return h
	}
	r.holdRows(t, imp, bulkimport.KindBatches, wait("B1", "P9"), wait("B2", "P9"), wait("B3", "P8"))
	r.holdRows(t, imp, bulkimport.KindCustomerAccounts, held("X1", `{"source_key":"X1"}`))

	got, err := r.rows.ListOpenWaitingOn(t.Context(), r.tid, "products", []string{"P9"})
	require.NoError(t, err)
	require.Len(t, got, 2)
	for _, row := range got {
		require.Equal(t, "P9", row.WaitingFor().SourceKey)
	}
	none, err := r.rows.ListOpenWaitingOn(t.Context(), r.tid, "suppliers", []string{"P9"})
	require.NoError(t, err)
	require.Empty(t, none, "a parent of another kind with the same key has no children here")
	both, err := r.rows.ListOpenWaitingOn(t.Context(), r.tid, "products", []string{"P9", "P8"})
	require.NoError(t, err)
	require.Len(t, both, 3, "the children of every key asked")

	// a dismissed parent: the child stays open with parent_dismissed
	require.NoError(t, r.rows.UpdateByID(t.Context(), r.tid, got[0].ID(), func(row *inbox.Row) (bool, error) {
		return true, row.ParentDismissed(t0.Add(time.Minute))
	}))
	after, err := r.rows.GetByID(t.Context(), r.tid, got[0].ID())
	require.NoError(t, err)
	require.Equal(t, []inbox.Reason{{Code: inbox.CodeParentDismissed, Ref: &inbox.Ref{Kind: "products", SourceKey: "P9"}}}, after.Reasons())
	require.Equal(t, inbox.StatusOpen, after.Status())
}

// Claims run before holds in a chunk (ADR 0081): a chunk that lands S1 and holds a later S1 row as a
// duplicate in the workbook leaves that duplicate open (one held, the chunk's one failed row), never
// resolved with the landed row's record.
func TestLandRows_ClaimsBeforeHolds(t *testing.T) {
	t.Parallel()
	r := newLedgerRig(t)
	imp, record := uuid.NewString(), uuid.NewString()
	dup := held("S1", `{"source_key":"S1","name":"Acme again"}`, bulkimport.Reason{Code: bulkimport.CodeDuplicateInWorkbook, Field: bulkimport.FieldSourceKey})
	var n int
	require.NoError(t, r.inTx(t, func(ctx context.Context) error {
		var err error
		n, err = r.land.Handle(ctx, command.LandRowsCommand{TenantID: r.tid, ImportID: imp, Kind: bulkimport.KindSuppliers, Actor: r.actor,
			Claims: map[string]string{"S1": record}, Holds: []bulkimport.Held{dup}})
		return err
	}))
	require.Equal(t, 1, n, "the duplicate is the chunk's one failed row")
	open := r.open(t, bulkimport.KindSuppliers, "S1")
	require.Len(t, open, 1)
	require.Equal(t, inbox.StatusOpen, open[0].Status())
	require.Equal(t, []inbox.Reason{{Code: bulkimport.CodeDuplicateInWorkbook, Field: bulkimport.FieldSourceKey}}, open[0].Reasons())
	require.Equal(t, map[string]query.KnownKey{"S1": {RecordID: record, ImportID: imp}}, r.knownKeys(t, bulkimport.KindSuppliers, "S1"))
}

// Two imports holding the same row at once leave one open row: the second waits on the open-twin
// index and refreshes the first's row; only one of them counts it new.
func TestInbox_ConcurrentHoldsKeepOneOpenTwin(t *testing.T) {
	t.Parallel()
	r := newLedgerRig(t)
	row := held("B1", `{"source_key":"B1","batch_number":"NX01"}`)
	var wg sync.WaitGroup
	counts := make([]int, 2)
	errs := make([]error, 2)
	start := make(chan struct{})
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = r.inTx(t, func(ctx context.Context) error {
				var err error
				counts[i], err = r.land.Handle(ctx, command.LandRowsCommand{TenantID: r.tid, ImportID: uuid.NewString(),
					Kind: bulkimport.KindBatches, Actor: r.actor, Holds: []bulkimport.Held{row}})
				return err
			})
		}()
	}
	close(start)
	wg.Wait()
	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	require.Equal(t, 1, counts[0]+counts[1])
	open := r.open(t, bulkimport.KindBatches, "B1")
	require.Len(t, open, 1)
	require.Equal(t, 1, open[0].Version(), "the second hold refreshed the first's row")
}

// Two chunks that hold the same new rows in opposite order both succeed: the repository writes in
// (kind, source key, fingerprint) order, so the two inserts lock the open-twin index in one order
// and the second waits instead of deadlocking (40P01). A full chunk (500 rows) widens the window in
// which an unordered pair of inserts would cross.
func TestInbox_ConcurrentHoldsInOppositeOrderNeverDeadlock(t *testing.T) {
	t.Parallel()
	r := newLedgerRig(t)
	const n = 500
	asc := make([]bulkimport.Held, n)
	desc := make([]bulkimport.Held, n)
	keys := make([]string, n)
	for i := range n {
		keys[i] = fmt.Sprintf("B%04d", i)
		asc[i] = held(keys[i], fmt.Sprintf(`{"source_key":%q,"batch_number":"NX%04d"}`, keys[i], i))
		desc[n-1-i] = asc[i]
	}
	var wg sync.WaitGroup
	counts := make([]int, 2)
	errs := make([]error, 2)
	start := make(chan struct{})
	for i, rows := range [][]bulkimport.Held{asc, desc} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = r.inTx(t, func(ctx context.Context) error {
				var err error
				counts[i], err = r.land.Handle(ctx, command.LandRowsCommand{TenantID: r.tid, ImportID: uuid.NewString(),
					Kind: bulkimport.KindBatches, Actor: r.actor, Holds: rows})
				return err
			})
		}()
	}
	close(start)
	wg.Wait()
	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	require.Equal(t, n, counts[0]+counts[1])
	open := r.open(t, bulkimport.KindBatches, keys...)
	require.Len(t, open, n, "one open row per held row")
}

// A per-row commit carries its to-fix rows as failed, and a retry from the inbox is its own outcome
// in the chunk ledger; both are recorded on the line.
func TestImportLogRepository_PerRowChunkAndRetry(t *testing.T) {
	t.Parallel()
	repo, tx := newRepo(t)
	tid := tenant.ID(uuid.NewString())
	h := command.NewRecordChunkHandler(tx, repo.Chunks(), repo)
	imp := uuid.New()
	base := bulkimport.ChunkFacts{ImportID: imp, Kind: bulkimport.KindBatches, FileName: "import.xlsx", OperatorPersonID: uuid.New()}
	commit, retry := base, base
	commit.ChunkID, commit.Created, commit.Incomplete, commit.AlreadyThere, commit.Failed, commit.LastChunk, commit.At = uuid.New(), 8, 3, 1, 2, true, t0
	retry.ChunkID, retry.Created, retry.Retry, retry.At = uuid.New(), 1, true, t0.Add(time.Hour)
	for _, o := range []command.ChunkOutcome{{Facts: commit, TenantID: tid, Committed: true}, {Facts: retry, TenantID: tid, Committed: true}, {Facts: retry, TenantID: tid, Committed: true}} {
		require.NoError(t, h.Handle(t.Context(), o))
	}
	e, err := repo.GetByID(t.Context(), tid, importlog.ID(imp.String()))
	require.NoError(t, err)
	require.Equal(t, "batches", e.Kind())
	require.Equal(t, 9, e.Created())
	require.Equal(t, 1, e.Failed())
	require.Equal(t, importlog.StatusDone, e.Status())
	require.True(t, e.UpdatedAt().Equal(t0))
}

// No Postgres text or jsonb value holds U+0000, whichever kind built the payload: the hold stores the
// row without it, a key holding one is held as no key, and the ledger never reads such a key.
func TestLandRows_NeverHandsPostgresANUL(t *testing.T) {
	t.Parallel()
	r := newLedgerRig(t)
	n := r.holdRows(t, uuid.NewString(), bulkimport.KindSuppliers,
		held("S\x001", `{"source_key":"S\u00001","name":"Key Co"}`, bulkimport.Reason{Code: bulkimport.CodeInvalidCharacters, Field: bulkimport.FieldSourceKey}),
		held("N1", `{"source_key":"N1","name":"Nul\u0000Co"}`, bulkimport.Reason{Code: bulkimport.CodeInvalidCharacters, Field: "name"}))
	require.Equal(t, 2, n)
	open := r.open(t, bulkimport.KindSuppliers, "N1")
	require.Len(t, open, 1)
	require.JSONEq(t, `{"source_key":"N1","name":"NulCo"}`, string(open[0].Payload()))
	require.Empty(t, r.knownKeys(t, bulkimport.KindSuppliers, "S\x001", "N1"))
}

// A child row linking to a parent key that holds U+0000 (a batch's product, an opening bill's party):
// Parents.Link makes the link cell to fix, never a wait, and even a kind that held such a wait, or
// such a ref in its reasons or a member name, hands Postgres no NUL: the commit holds the row.
func TestLandRows_AParentKeyHoldingNULNeverReachesPostgres(t *testing.T) {
	t.Parallel()
	r := newLedgerRig(t)
	_, linked := bulkimport.Parents{}.Link(bulkimport.Ref{Kind: bulkimport.KindProducts, SourceKey: "P\x001"})
	require.Equal(t, &bulkimport.Reason{Code: bulkimport.CodeInvalidCharacters}, linked)
	linked.Field = "product_key"
	bad := &bulkimport.Ref{Kind: bulkimport.KindProducts, SourceKey: "P\x002"}
	n := r.holdRows(t, uuid.NewString(), bulkimport.KindBatches,
		held("B1", `{"source_key":"B1","product_key":"P\u00001"}`, *linked),
		bulkimport.Held{SourceKey: "B2", Payload: json.RawMessage(`{"source_key":"B2","product\u0000_key":"P\u00002"}`),
			Reasons: []bulkimport.Reason{{Code: bulkimport.CodeWaitingFor, Field: "product_key", Ref: bad}}, WaitingFor: bad})
	require.Equal(t, 2, n)
	open := r.open(t, bulkimport.KindBatches, "B1", "B2")
	require.Len(t, open, 2)
	for _, row := range open {
		require.NotContains(t, string(row.Payload()), `\u0000`)
		require.Nil(t, row.WaitingFor(), "a wait no claim could end is no wait")
		for _, reason := range row.Reasons() {
			if reason.Ref != nil {
				require.Equal(t, "P2", reason.Ref.SourceKey)
			}
		}
	}
}
