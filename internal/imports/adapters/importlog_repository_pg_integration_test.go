//go:build integration

// SQL-CONTRACT COVERAGE for this file (ADR 0062): imports.import_log and imports.import_chunks
// against real Postgres under RLS: the round trip, tenant isolation, the newest-first keyset list,
// the natural-key chunk ledger, the ledger row and the line in one transaction, and the identity
// chunk events recorded through the real subscriber, command and repository.
//
// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn
//   timeouts + package-level `task ci:test:int -timeout=15m` bound execution.
//
// arch-test:no-synctest — real Postgres round trips; virtual time cannot model them.
//
// arch-test:parallel-safe — every test mints FRESH tenant and import ids and both tables are
// RLS-scoped, so tests are isolated by tenant.

package adapters_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/imports/adapters"
	"github.com/leadkart/leadkart-go/internal/imports/adapters/db"
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/ports/subscribers"
)

var t0 = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

func newRepo(t *testing.T) (*adapters.ImportLogRepository, *pg.Transactor) {
	t.Helper()
	p := importsPool(t)
	tx := pg.NewTransactor(p)
	return adapters.NewImportLogRepository(p, tx), tx
}

func newEntry(t *testing.T, tid tenant.ID, kind string, started time.Time, actor importlog.Actor) *importlog.Entry {
	t.Helper()
	e, err := importlog.New(tid, importlog.ID(uuid.NewString()), kind, kind+".xlsx", actor,
		importlog.Chunk{ID: uuid.NewString(), Committed: true, Created: 5, At: started})
	require.NoError(t, err)
	return e
}

// errProbe rolls back a probe's transaction.
var errProbe = errors.New("probe: roll back")

// ledgerHolds reports whether the tenant's ledger holds the chunk: the shipped insert, in a
// transaction rolled back, writes nothing for a chunk id already there.
func ledgerHolds(t *testing.T, tx *pg.Transactor, tid tenant.ID, id importlog.ID, chunk string) bool {
	t.Helper()
	var n int64
	err := tx.WithinTxPgxTenant(t.Context(), tid.String(), func(ctx context.Context, q pgx.Tx) error {
		var qerr error
		n, qerr = db.New(importsPool(t)).WithTx(q).InsertImportChunk(ctx, db.InsertImportChunkParams{
			ChunkID: pgUUID(t, chunk), ImportID: pgUUID(t, id.String()), TenantID: pgUUID(t, tid.String()),
			Outcome: "refused", Failed: 1, RecordedAt: pgconv.PgRequiredTimestamp(t0),
		})
		if qerr != nil {
			return qerr
		}
		return errProbe
	})
	require.ErrorIs(t, err, errProbe)
	return n == 0
}

func pgUUID(t *testing.T, s string) pgtype.UUID {
	t.Helper()
	u, err := pgconv.ParseUUID("id", s)
	require.NoError(t, err)
	return u
}

func TestImportLogRepository_RoundTripAndRLS(t *testing.T) {
	t.Parallel()
	repo, tx := newRepo(t)
	a, b := tenant.ID(uuid.NewString()), tenant.ID(uuid.NewString())
	member := importlog.Actor{MembershipID: membership.ID(uuid.NewString())}
	staff := importlog.Actor{OperatorPersonID: importlog.PersonID(uuid.NewString())}

	// three users imports a minute apart, one customers import, all of A; one users import of B
	var users []*importlog.Entry
	for i := range 3 {
		e := newEntry(t, a, "users", t0.Add(time.Duration(i)*time.Minute), member)
		if i == 1 {
			e = newEntry(t, a, "users", t0.Add(time.Minute), staff)
		}
		require.NoError(t, repo.Add(t.Context(), e))
		users = append(users, e)
	}
	require.NoError(t, repo.Add(t.Context(), newEntry(t, a, "customers", t0.Add(time.Hour), member)))
	other := newEntry(t, b, "users", t0.Add(time.Hour), member)
	require.NoError(t, repo.Add(t.Context(), other))

	got, err := repo.GetByID(t.Context(), a, users[1].ID())
	require.NoError(t, err)
	require.Equal(t, users[1].Actor(), got.Actor(), "LeadKart staff are kept as the operator, not a member")
	require.Equal(t, "users.xlsx", got.FileName())
	require.Equal(t, 5, got.Created())
	require.Equal(t, importlog.StatusRunning, got.Status())
	require.True(t, got.StartedAt().Equal(t0.Add(time.Minute)))

	// tenant B reads nothing of A's, by id or in the list; A's list does not show B's
	_, err = repo.GetByID(t.Context(), b, users[0].ID())
	require.ErrorIs(t, err, importlog.ErrNotFound)
	_, err = repo.GetByID(t.Context(), a, other.ID())
	require.ErrorIs(t, err, importlog.ErrNotFound)
	err = repo.UpdateByID(t.Context(), b, users[0].ID(), func(*importlog.Entry) (bool, error) { return true, nil })
	require.ErrorIs(t, err, importlog.ErrNotFound)
	// inside B's transaction, the shipped read naming A's tenant explicitly still finds nothing:
	// row-level security, not only the tenant predicate, keeps A's line from B
	err = tx.WithinTxPgxTenant(t.Context(), b.String(), func(ctx context.Context, q pgx.Tx) error {
		_, qerr := db.New(importsPool(t)).WithTx(q).GetImportLog(ctx, db.GetImportLogParams{
			TenantID: pgUUID(t, a.String()), ID: pgUUID(t, users[0].ID().String()),
		})
		return qerr
	})
	require.ErrorIs(t, err, pgx.ErrNoRows, "row-level security lets tenant B see tenant A's imports")

	// newest first, keyset paged, one kind only
	page1, err := repo.ListByKind(t.Context(), a, "users", pagination.Cursor{}, 2)
	require.NoError(t, err)
	require.Len(t, page1, 2)
	require.Equal(t, users[2].ID(), page1[0].ID())
	require.Equal(t, users[1].ID(), page1[1].ID())
	page2, err := repo.ListByKind(t.Context(), a, "users", pagination.Cursor{SortValue: page1[1].StartedAt(), ID: page1[1].ID().String()}, 2)
	require.NoError(t, err)
	require.Len(t, page2, 1)
	require.Equal(t, users[0].ID(), page2[0].ID())
	leads, err := repo.ListByKind(t.Context(), a, "customers", pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, leads, 1)
}

func TestImportLogRepository_UpdateStoresTheLine(t *testing.T) {
	t.Parallel()
	repo, _ := newRepo(t)
	tid := tenant.ID(uuid.NewString())
	e := newEntry(t, tid, "users", t0, importlog.Actor{})
	require.NoError(t, repo.Add(t.Context(), e))
	require.NoError(t, repo.UpdateByID(t.Context(), tid, e.ID(), func(e *importlog.Entry) (bool, error) {
		e.Record(importlog.Chunk{ID: uuid.NewString(), Failed: 4, At: t0.Add(time.Minute)})
		return true, nil
	}))
	// a no-op mutator writes nothing
	require.NoError(t, repo.UpdateByID(t.Context(), tid, e.ID(), func(e *importlog.Entry) (bool, error) {
		e.Record(importlog.Chunk{ID: uuid.NewString(), Committed: true, Created: 100, Last: true, At: t0.Add(2 * time.Minute)})
		return false, nil
	}))
	got, err := repo.GetByID(t.Context(), tid, e.ID())
	require.NoError(t, err)
	require.Equal(t, 5, got.Created())
	require.Equal(t, 4, got.Failed())
	require.Equal(t, importlog.StatusStopped, got.Status())
	require.True(t, got.UpdatedAt().Equal(t0.Add(time.Minute)))
	require.True(t, got.Actor().MembershipID.IsZero() && got.Actor().OperatorPersonID.IsZero())
}

func TestImportLogRepository_TheLedgerRecordsAChunkOnce(t *testing.T) {
	t.Parallel()
	repo, tx := newRepo(t)
	tid := tenant.ID(uuid.NewString())
	e := newEntry(t, tid, "users", t0, importlog.Actor{})
	c := importlog.Chunk{ID: uuid.NewString(), Failed: 2, At: t0}
	var first, again bool
	require.NoError(t, tx.WithinTenantTx(t.Context(), tid.String(), func(ctx context.Context) error {
		var err error
		if first, err = repo.Chunks().Add(ctx, tid, e.ID(), c); err != nil {
			return err
		}
		return repo.Add(ctx, e)
	}))
	again, err := repo.Chunks().Add(t.Context(), tid, e.ID(), c)
	require.NoError(t, err)
	require.True(t, first)
	require.False(t, again, "a chunk id already in the ledger is not recorded again")
	require.True(t, ledgerHolds(t, tx, tid, e.ID(), c.ID))
	require.False(t, ledgerHolds(t, tx, tid, e.ID(), uuid.NewString()), "the probe reads a chunk never recorded as held")
	// No DELETE on either table, no UPDATE on the ledger: pinned by the grants migration and
	// TestAppRoleHasPrivilegesOnEveryApplicationTable (internal/common/pg).
}

// The import id is minted by the client, so another company may send one a company already used
// (a client bug, or an operator's draft carried across a scope switch). The line is keyed by
// (tenant, id): B's chunk opens B's own line and A's is untouched; nothing is retried or
// dead-lettered.
func TestRecordChunk_AnotherCompanysImportIDOpensItsOwnLine(t *testing.T) {
	t.Parallel()
	repo, tx := newRepo(t)
	a, b := tenant.ID(uuid.NewString()), tenant.ID(uuid.NewString())
	e := newEntry(t, a, "users", t0, importlog.Actor{})
	require.NoError(t, repo.Add(t.Context(), e))

	h := command.NewRecordChunkHandler(tx, repo.Chunks(), repo)
	chunk := uuid.New()
	require.NoError(t, h.Handle(t.Context(), command.ChunkOutcome{TenantID: b, Committed: true, Facts: bulkimport.ChunkFacts{
		ImportID: uuid.MustParse(e.ID().String()), ChunkID: chunk, Kind: bulkimport.KindUsers, FileName: "b.csv", Created: 9, At: t0,
	}}))
	mine, err := repo.GetByID(t.Context(), b, e.ID())
	require.NoError(t, err)
	require.Equal(t, 9, mine.Created())
	require.Equal(t, "b.csv", mine.FileName())
	require.True(t, ledgerHolds(t, tx, b, e.ID(), chunk.String()), "B's chunk is in B's ledger")
	theirs, err := repo.GetByID(t.Context(), a, e.ID())
	require.NoError(t, err)
	require.Equal(t, 5, theirs.Created())
	require.Equal(t, "users.xlsx", theirs.FileName())
}

// failingLines is the shipped repository whose line insert fails: the chunk's unit of work must
// then keep no ledger row either.
type failingLines struct{ *adapters.ImportLogRepository }

var errLineWrite = errors.New("line write refused")

func (failingLines) Add(context.Context, *importlog.Entry) error { return errLineWrite }

// The ledger row and the line are one unit of work: when the line cannot be written, the ledger row
// is rolled back with it, so a redelivery finds the chunk unrecorded and records it.
func TestRecordChunk_TheLedgerRowAndTheLineCommitTogether(t *testing.T) {
	t.Parallel()
	repo, tx := newRepo(t)
	tid := tenant.ID(uuid.NewString())
	importID, chunk := uuid.New(), uuid.New()
	o := command.ChunkOutcome{TenantID: tid, Committed: true, Facts: bulkimport.ChunkFacts{
		ImportID: importID, ChunkID: chunk, Kind: bulkimport.KindUsers, FileName: "team.csv", Created: 4, At: t0,
	}}

	err := command.NewRecordChunkHandler(tx, repo.Chunks(), failingLines{repo}).Handle(t.Context(), o)
	require.ErrorIs(t, err, errLineWrite)
	require.False(t, ledgerHolds(t, tx, tid, importlog.ID(importID.String()), chunk.String()), "the ledger kept a chunk whose line was never written")

	require.NoError(t, command.NewRecordChunkHandler(tx, repo.Chunks(), repo).Handle(t.Context(), o), "the redelivery")
	got, err := repo.GetByID(t.Context(), tid, importlog.ID(importID.String()))
	require.NoError(t, err)
	require.Equal(t, 4, got.Created())
}

func silentLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// The identity chunk events, through the real subscriber, command and repository: two committed
// chunks (one delivered twice), a refusal, and the refusal of the same command again (the retried
// 422: a new event, the same derived chunk id). The line counts both chunks' members, the failed
// rows once, and reads stopped.
func TestImportLogSubscriber_FromIdentityEvents(t *testing.T) {
	t.Parallel()
	repo, tx := newRepo(t)
	sub := subscribers.NewIdentityChunksSubscriber(command.NewRecordChunkHandler(tx, repo.Chunks(), repo), silentLog())
	tid, importID, actor := uuid.New(), uuid.New(), uuid.New()
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	facts := func(chunk uuid.UUID, created, failed int, at time.Time) bulkimport.ChunkFacts {
		return bulkimport.ChunkFacts{ImportID: importID, ChunkID: chunk, Kind: bulkimport.KindUsers, FileName: "team.xlsx",
			ActorMembershipID: actor, Created: created, Failed: failed, At: at}
	}
	const n = 500
	c1 := &identityevents.MembersImportedV1{ChunkFacts: facts(uuid.New(), n, 0, t0), TenantIDClaim: tid}
	c2 := &identityevents.MembersImportedV1{ChunkFacts: facts(uuid.New(), n, 0, t0.Add(time.Minute)), TenantIDClaim: tid}
	refusalChunk := bulkimport.RefusalChunkID(tid, importID, uuid.New())
	refused := &identityevents.MemberImportRefusedV1{ChunkFacts: facts(refusalChunk, 0, 3, t0.Add(2*time.Minute)), TenantIDClaim: tid}
	retried := &identityevents.MemberImportRefusedV1{ChunkFacts: facts(refusalChunk, 0, 3, t0.Add(3*time.Minute)), TenantIDClaim: tid}

	require.NoError(t, sub.HandleMembersImported(ctx, c1))
	require.NoError(t, sub.HandleMembersImported(ctx, c2))
	require.NoError(t, sub.HandleMembersImported(ctx, c2), "redelivery")
	require.NoError(t, sub.HandleMemberImportRefused(ctx, refused))
	require.NoError(t, sub.HandleMemberImportRefused(ctx, retried), "the retried refusal")

	got, err := repo.GetByID(t.Context(), tenant.ID(tid.String()), importlog.ID(importID.String()))
	require.NoError(t, err)
	require.Equal(t, 2*n, got.Created())
	require.Equal(t, 3, got.Failed(), "the retried refusal counted twice")
	require.Equal(t, importlog.StatusStopped, got.Status())
	require.True(t, got.StartedAt().Equal(t0))
	require.True(t, got.UpdatedAt().Equal(t0.Add(2*time.Minute)), "the retried refusal moved the line")
	require.Equal(t, membership.ID(actor.String()), got.Actor().MembershipID)
}
