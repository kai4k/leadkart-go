//go:build integration

// SQL-CONTRACT COVERAGE for this file (ADR 0062, design 2026-12-12 §4.2.3): the inbox projection
// (ApplyChunkHandler) over imports.claimed_keys and imports.inbox_rows against real Postgres under
// RLS: a claim and a hold of one key end resolved in either order, claimed keys are added once per
// company and never rewritten, and the apply and the import log's ledger row are one transaction.
//
// arch-test:no-timeout-needed — per-test clone database + pgxpool conn
//   timeouts + package-level `task ci:test:int -timeout=15m` bound execution.
//
// arch-test:no-synctest — real Postgres round trips; virtual time cannot model them.
//
// RLS-scoped, so tests are isolated by tenant.

package adapters_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/imports/adapters"
	"github.com/leadkart/leadkart-go/internal/imports/adapters/db"
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
	"github.com/leadkart/leadkart-go/internal/imports/ports/subscribers"
)

// projectionRig is the inbox projection over the shared pool, for one fresh company: the shipped
// handlers and repositories, the apply and the log's record in one tenant transaction per chunk.
type projectionRig struct {
	tid     tenancy.ID
	tx      *pg.Transactor
	rows    *adapters.InboxRepository
	claimed *adapters.ClaimedKeys
	apply   command.ApplyChunkHandler
	record  command.RecordChunkHandler
	actor   uuid.UUID
}

func newProjectionRig(t *testing.T) *projectionRig {
	t.Helper()
	return newProjectionRigOver(importsPool(t))
}

func newProjectionRigOver(p *pgxpool.Pool) *projectionRig {
	tx := pg.NewTransactor(p)
	log := adapters.NewImportLogRepository(p, tx)
	rows := adapters.NewInboxRepository(p, tx)
	claimed := adapters.NewClaimedKeys(p, tx)
	return &projectionRig{
		tid: tenancy.ID(uuid.NewString()), tx: tx, rows: rows, claimed: claimed, actor: uuid.New(),
		apply: newApplyHandler(p, tx, log), record: command.NewRecordChunkHandler(log.Chunks(), log, adapters.NewOutboxEnqueuer()),
	}
}

// countedRig is the rig over a pool that counts its statements. A large apply is held to a statement
// budget, not a clock: a statement per row is what would outlast a handler attempt.
func countedRig(t *testing.T) (*projectionRig, *pgxpool.Pool, *pgtest.QueryCounter) {
	t.Helper()
	counter := pgtest.NewQueryCounter()
	cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN(t))
	require.NoError(t, err)
	cfg.ConnConfig.Tracer = counter
	p, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(p.Close)
	return newProjectionRigOver(p), p, counter
}

// newApplyHandler is the shipped inbox apply over the pool, as cmd/worker wires it.
func newApplyHandler(p *pgxpool.Pool, tx *pg.Transactor, log *adapters.ImportLogRepository) command.ApplyChunkHandler {
	return command.NewApplyChunkHandler(log.Chunks(), adapters.NewClaimedKeys(p, tx), adapters.NewInboxRepository(p, tx),
		adapters.NewOutboxEnqueuer(), func() time.Time { return t0 },
		slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// newIngest is the shipped ingest the subscribers share, as cmd/worker wires it.
func newIngest(t *testing.T, tx *pg.Transactor, log *adapters.ImportLogRepository) subscribers.ChunkIngest {
	t.Helper()
	return subscribers.NewChunkIngest(tx, newApplyHandler(importsPool(t), tx, log), command.NewRecordChunkHandler(log.Chunks(), log, adapters.NewOutboxEnqueuer()))
}

// recordIn runs the record handler as the subscriber does: in a tenant transaction of its own opening.
func recordIn(t *testing.T, tx *pg.Transactor, h command.RecordChunkHandler, o command.ChunkOutcome) error {
	t.Helper()
	return tx.WithinTenantTx(t.Context(), tenancy.ID(o.TenantID), func(ctx context.Context) error { return h.Handle(ctx, o) })
}

// deliver applies one chunk event the way the subscriber does: apply and record in one transaction.
func (r *projectionRig) deliver(t *testing.T, kind bulkimport.Kind, importID uuid.UUID, f bulkimport.ChunkFacts) error {
	t.Helper()
	f.Kind, f.ImportID, f.FileName, f.ActorMembershipID, f.At = kind, importID, "f.xlsx", r.actor, t0
	if f.ChunkID == uuid.Nil {
		f.ChunkID = uuid.New()
	}
	f.Failed = len(f.Holds)
	return r.tx.WithinTenantTx(t.Context(), tenancy.ID(r.tid), func(ctx context.Context) error {
		if _, err := r.apply.Handle(ctx, command.ApplyChunk{TenantID: r.tid, Kind: kind, Facts: f}); err != nil {
			return err
		}
		return r.record.Handle(ctx, command.ChunkOutcome{Facts: f, TenantID: r.tid, Committed: true})
	})
}

func (r *projectionRig) rowsOf(t *testing.T, kind bulkimport.Kind, key string) []*inbox.Row {
	t.Helper()
	all, err := r.rows.ListByFilter(t.Context(), r.tid, inbox.Filter{Kinds: []string{string(kind)}}, pagination.Cursor{}, 100)
	require.NoError(t, err)
	var out []*inbox.Row
	for _, row := range all {
		if row.SourceKey() == key {
			out = append(out, row)
		}
	}
	return out
}

func claim(key, record string) []bulkimport.Claim {
	return []bulkimport.Claim{{SourceKey: key, RecordID: record}}
}

// Claim and hold of one key end with the row resolved, whichever event the inbox applies first: no
// orphan open row under a claimed key (the race ADR 0081 accepted).
func TestImportInbox_ConvergesInEitherOrder(t *testing.T) {
	t.Parallel()
	r := newProjectionRig(t)
	imp := uuid.New()
	recA, recB := uuid.NewString(), uuid.NewString()
	hold := func(key string) []bulkimport.Held {
		return []bulkimport.Held{held(key, `{"source_key":"`+key+`","mrp":"x"}`)}
	}

	// the hold first, then the claim
	require.NoError(t, r.deliver(t, bulkimport.KindProducts, imp, bulkimport.ChunkFacts{Holds: hold("A")}))
	require.Equal(t, inbox.StatusOpen, r.rowsOf(t, bulkimport.KindProducts, "A")[0].Status())
	require.NoError(t, r.deliver(t, bulkimport.KindProducts, imp, bulkimport.ChunkFacts{Created: 1, Claims: claim("A", recA)}))

	// the claim first, then the hold
	require.NoError(t, r.deliver(t, bulkimport.KindProducts, imp, bulkimport.ChunkFacts{Created: 1, Claims: claim("B", recB)}))
	require.NoError(t, r.deliver(t, bulkimport.KindProducts, imp, bulkimport.ChunkFacts{Holds: hold("B")}))

	a, b := r.rowsOf(t, bulkimport.KindProducts, "A"), r.rowsOf(t, bulkimport.KindProducts, "B")
	require.Len(t, a, 1)
	require.Len(t, b, 1)
	require.Equal(t, inbox.StatusResolved, a[0].Status())
	require.Equal(t, recA, a[0].RecordID())
	require.Equal(t, inbox.LandedCreated, a[0].ResolvedState())
	require.Equal(t, inbox.StatusResolved, b[0].Status())
	require.Equal(t, recB, b[0].RecordID())
	require.Equal(t, inbox.LandedAlreadyThere, b[0].ResolvedState())

	open, err := r.rows.ListByFilter(t.Context(), r.tid, inbox.Filter{Status: inbox.StatusOpen}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Empty(t, open)
}

// The claimed-keys read model lives under row-level security: another company sees none of a
// company's keys, and a key is added once (the first record stays). That the application role can
// neither rewrite nor delete one is pinned by internal/common/pg's privilege matrix.
func TestClaimedKeys_UnderRLS(t *testing.T) {
	t.Parallel()
	a, b := newProjectionRig(t), newProjectionRig(t)
	first, second := uuid.NewString(), uuid.NewString()
	add := func(r *projectionRig, kind bulkimport.Kind, key, record string) {
		t.Helper()
		require.NoError(t, r.claimed.AddMissing(t.Context(), r.tid, kind, claim(key, record)))
	}
	add(a, bulkimport.KindProducts, "K1", first)
	add(a, bulkimport.KindProducts, "K1", second) // insert-if-absent: no error, no change
	add(a, bulkimport.KindSuppliers, "K1", second)

	got, err := a.claimed.ListByKeys(t.Context(), a.tid, bulkimport.KindProducts, []string{"K1", "K2"})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"K1": first}, got)
	got, err = a.claimed.ListByKeys(t.Context(), a.tid, bulkimport.KindSuppliers, []string{"K1"})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"K1": second}, got, "the same key names a product and a supplier")

	got, err = b.claimed.ListByKeys(t.Context(), b.tid, bulkimport.KindProducts, []string{"K1"})
	require.NoError(t, err)
	require.Empty(t, got, "another company sees none of it")

	// Inside B's session the shipped read naming A's tenant finds nothing, and the shipped insert of A's
	// tenant id is refused (42501): row-level security, not only the tenant predicate, confines it.
	err = b.tx.WithinTxPgxTenant(t.Context(), tenancy.ID(b.tid), func(ctx context.Context, q pgx.Tx) error {
		rows, qerr := db.New(importsPool(t)).WithTx(q).ListClaimedKeys(ctx, db.ListClaimedKeysParams{
			TenantID: pgUUID(t, a.tid.String()), Kind: string(bulkimport.KindProducts), SourceKeys: []string{"K1"}})
		require.NoError(t, qerr)
		require.Empty(t, rows, "row-level security lets tenant B see tenant A's claimed keys")
		return nil
	})
	require.NoError(t, err)
	err = b.tx.WithinTxPgxTenant(t.Context(), tenancy.ID(b.tid), func(ctx context.Context, q pgx.Tx) error {
		_, qerr := db.New(importsPool(t)).WithTx(q).InsertClaimedKeys(ctx, db.InsertClaimedKeysParams{
			TenantID: pgUUID(t, a.tid.String()), Kinds: []string{string(bulkimport.KindProducts)}, SourceKeys: []string{"K9"},
			RecordIds: []pgtype.UUID{pgUUID(t, uuid.NewString())}})
		return qerr
	})
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	require.Equal(t, "42501", pgErr.Code, "an insert of another company's tenant id violates the policy")
	got, err = a.claimed.ListByKeys(t.Context(), a.tid, bulkimport.KindProducts, []string{"K9"})
	require.NoError(t, err)
	require.Empty(t, got)
}

// The projection never refuses a well-formed event, and the apply and the log's ledger row are one
// transaction: a delivery that fails after the apply leaves neither.
func TestImportInbox_ApplyAndRecordAreOneTransaction(t *testing.T) {
	t.Parallel()
	r := newProjectionRig(t)
	imp, chunk := uuid.New(), uuid.New()
	facts := bulkimport.ChunkFacts{ChunkID: chunk, Holds: []bulkimport.Held{held("A", `{"source_key":"A"}`)}}

	err := r.tx.WithinTenantTx(t.Context(), tenancy.ID(r.tid), func(ctx context.Context) error {
		f := facts
		f.Kind, f.ImportID, f.FileName, f.ActorMembershipID, f.At, f.Failed = bulkimport.KindProducts, imp, "f.xlsx", r.actor, t0, 1
		if _, err := r.apply.Handle(ctx, command.ApplyChunk{TenantID: r.tid, Kind: bulkimport.KindProducts, Facts: f}); err != nil {
			return err
		}
		return context.Canceled // the record step fails: W2, everything rolls back
	})
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, r.rowsOf(t, bulkimport.KindProducts, "A"), "W2: the apply rolled back with the chunk's ledger row")

	require.NoError(t, r.deliver(t, bulkimport.KindProducts, imp, facts), "redelivered, then applied once")
	require.NoError(t, r.deliver(t, bulkimport.KindProducts, imp, facts), "W3: redelivered after the commit")
	require.Len(t, r.rowsOf(t, bulkimport.KindProducts, "A"), 1)
}
