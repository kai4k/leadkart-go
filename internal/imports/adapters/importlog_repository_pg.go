// Package adapters holds the imports module's outbound adapters (ADR 0002): the pgx/sqlc-backed
// import log repository and chunk ledger. Concrete types; app/ consumers depend on the domain
// interfaces.
package adapters

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/imports/adapters/db"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
)

// ImportLogRepository is the import log over imports.import_log and imports.import_chunks. Every
// method joins the tenant transaction on ctx (the chunk handler's unit of work: the ledger row and
// the line commit together), else opens a tenant transaction of its own; row-level security and an
// explicit tenant predicate both confine it to the company.
type ImportLogRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewImportLogRepository wires the repository.
func NewImportLogRepository(pool *pgxpool.Pool, tx *pg.Transactor) *ImportLogRepository {
	return &ImportLogRepository{tx: tx, q: db.New(pool)}
}

var (
	_ importlog.Repository  = (*ImportLogRepository)(nil)
	_ importlog.ChunkLedger = (*ImportChunkLedger)(nil)
)

// ImportChunkLedger is the chunk ledger over imports.import_chunks. It shares its repository's
// transactor, so a chunk and its line commit in the same tenant transaction.
type ImportChunkLedger struct {
	log *ImportLogRepository
}

// Chunks returns the chunk ledger beside this import log.
func (r *ImportLogRepository) Chunks() *ImportChunkLedger {
	return &ImportChunkLedger{log: r}
}

// runInTx joins the tenant transaction on ctx (refused when it is another company's or not a
// tenant transaction), else runs fn in a fresh tenant transaction.
func (r *ImportLogRepository) runInTx(ctx context.Context, tenantID tenancy.ID, fn func(ctx context.Context, tx pgx.Tx) error) error {
	return r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), fn)
}

// Add satisfies [importlog.ChunkLedger]: ON CONFLICT (chunk_id) DO NOTHING, so a chunk already
// recorded answers false and writes nothing.
func (l *ImportChunkLedger) Add(ctx context.Context, tenantID tenancy.ID, id importlog.ID, c importlog.Chunk) (bool, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return false, err
	}
	iid, err := pgconv.ParseUUID("import id", id.String())
	if err != nil {
		return false, err
	}
	cid, err := pgconv.ParseUUID("chunk id", c.ID)
	if err != nil {
		return false, err
	}
	created, err := count(c.Created)
	if err != nil {
		return false, err
	}
	failed, err := count(c.Failed)
	if err != nil {
		return false, err
	}
	outcome := "refused"
	switch {
	case c.Retry:
		outcome = "retried"
	case c.Committed:
		outcome = "committed"
	}
	var added bool
	err = l.log.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		n, qerr := l.log.q.WithTx(tx).InsertImportChunk(ctx, db.InsertImportChunkParams{
			ChunkID: cid, ImportID: iid, TenantID: tid, Outcome: outcome, Created: created, Failed: failed,
			RecordedAt: pgconv.PgRequiredTimestamp(c.At),
		})
		added = n == 1
		return qerr
	})
	if err != nil {
		return false, fmt.Errorf("import log: add chunk: %w", err)
	}
	return added, nil
}

// ExistsChunk satisfies [importlog.ChunkLedger].
func (l *ImportChunkLedger) ExistsChunk(ctx context.Context, tenantID tenancy.ID, chunkID string) (bool, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return false, err
	}
	cid, err := pgconv.ParseUUID("chunk id", chunkID)
	if err != nil {
		return false, err
	}
	var exists bool
	err = l.log.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		var qerr error
		exists, qerr = l.log.q.WithTx(tx).ExistsImportChunk(ctx, db.ExistsImportChunkParams{TenantID: tid, ChunkID: cid})
		return qerr
	})
	if err != nil {
		return false, fmt.Errorf("import log: chunk exists: %w", err)
	}
	return exists, nil
}

// Add satisfies [importlog.Repository].
func (r *ImportLogRepository) Add(ctx context.Context, e *importlog.Entry) error {
	tid, iid, err := keys(e.TenantID(), e.ID())
	if err != nil {
		return err
	}
	actor, operator, err := actorColumns(e.Actor())
	if err != nil {
		return err
	}
	created, err := count(e.Created())
	if err != nil {
		return err
	}
	failed, err := count(e.Failed())
	if err != nil {
		return err
	}
	err = r.runInTx(ctx, e.TenantID(), func(ctx context.Context, tx pgx.Tx) error {
		return r.q.WithTx(tx).InsertImportLog(ctx, db.InsertImportLogParams{
			ID: iid, TenantID: tid, Kind: e.Kind(), FileName: e.FileName(), ActorMembershipID: actor, OperatorPersonID: operator,
			StartedAt: pgconv.PgRequiredTimestamp(e.StartedAt()), UpdatedAt: pgconv.PgRequiredTimestamp(e.UpdatedAt()),
			CreatedCount: created, FailedCount: failed, Status: string(e.Status()),
		})
	})
	if err != nil {
		return fmt.Errorf("import log: add: %w", err)
	}
	return nil
}

// GetByID satisfies [importlog.Repository].
func (r *ImportLogRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id importlog.ID) (*importlog.Entry, error) {
	tid, iid, err := keys(tenantID, id)
	if err != nil {
		return nil, err
	}
	var out *importlog.Entry
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		row, qerr := r.q.WithTx(tx).GetImportLog(ctx, db.GetImportLogParams{TenantID: tid, ID: iid})
		if qerr != nil {
			return qerr
		}
		out = entryFromRow(row)
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, importlog.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("import log: get: %w", err)
	}
	return out, nil
}

// UpdateByID satisfies [importlog.Repository]: the line is locked FOR UPDATE, so two chunks of one
// import (the committed and the refused handler run apart) are applied one after the other.
func (r *ImportLogRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id importlog.ID, mutator func(*importlog.Entry) (bool, error)) error {
	tid, iid, err := keys(tenantID, id)
	if err != nil {
		return err
	}
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		row, qerr := q.GetImportLogForUpdate(ctx, db.GetImportLogForUpdateParams{TenantID: tid, ID: iid})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return importlog.ErrNotFound
		}
		if qerr != nil {
			return qerr
		}
		e := entryFromRow(row)
		store, merr := mutator(e)
		if merr != nil || !store {
			return merr
		}
		created, cerr := count(e.Created())
		if cerr != nil {
			return cerr
		}
		failed, cerr := count(e.Failed())
		if cerr != nil {
			return cerr
		}
		return q.UpdateImportLog(ctx, db.UpdateImportLogParams{
			TenantID: tid, ID: iid,
			StartedAt: pgconv.PgRequiredTimestamp(e.StartedAt()), UpdatedAt: pgconv.PgRequiredTimestamp(e.UpdatedAt()),
			CreatedCount: created, FailedCount: failed, Status: string(e.Status()),
		})
	})
	if errors.Is(err, importlog.ErrNotFound) {
		return importlog.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("import log: update: %w", err)
	}
	return nil
}

// ListByKind satisfies [importlog.Repository].
func (r *ImportLogRepository) ListByKind(ctx context.Context, tenantID tenancy.ID, kind string, after pagination.Cursor, limit int) ([]*importlog.Entry, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	startedAt, cursorID := pagination.FirstPageSortValue(), uuid.Max
	if after.ID != "" {
		if cursorID, err = uuid.Parse(after.ID); err != nil {
			return nil, fmt.Errorf("import log: cursor: %w", pagination.ErrInvalidCursor)
		}
		startedAt = after.SortValue
	}
	if limit < 1 || limit > math.MaxInt32 {
		return nil, fmt.Errorf("import log: list: limit %d out of range", limit)
	}
	var out []*importlog.Entry
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListImportLogPage(ctx, db.ListImportLogPageParams{
			TenantID: tid, Kind: kind, CursorStartedAt: pgconv.PgRequiredTimestamp(startedAt), CursorID: pgconv.PgUUID(cursorID),
			RowLimit: int32(limit), //nolint:gosec // G115: bounded by the check above.
		})
		if qerr != nil {
			return qerr
		}
		out = make([]*importlog.Entry, 0, len(rows))
		for _, row := range rows {
			out = append(out, entryFromRow(row))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("import log: list: %w", err)
	}
	return out, nil
}

func keys(tenantID tenancy.ID, id importlog.ID) (tid, iid pgtype.UUID, err error) {
	if tid, err = pgconv.ParseUUID("tenant id", tenantID.String()); err != nil {
		return tid, iid, err
	}
	iid, err = pgconv.ParseUUID("import id", id.String())
	return tid, iid, err
}

func actorColumns(a importlog.Actor) (actor, operator pgtype.UUID, err error) {
	if !a.MembershipID.IsZero() {
		if actor, err = pgconv.ParseUUID("actor membership id", a.MembershipID.String()); err != nil {
			return actor, operator, err
		}
	}
	if !a.OperatorPersonID.IsZero() {
		operator, err = pgconv.ParseUUID("operator person id", a.OperatorPersonID.String())
	}
	return actor, operator, err
}

// count narrows a count to the column's int32.
func count(n int) (int32, error) {
	if n < 0 || n > math.MaxInt32 {
		return 0, fmt.Errorf("import log: count %d out of range", n)
	}
	return int32(n), nil
}

func entryFromRow(row db.ImportsImportLog) *importlog.Entry {
	a := actorOf(row.ActorMembershipID, row.OperatorPersonID)
	return importlog.UnmarshalFromDB(tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()), importlog.ID(pgconv.UUIDFromPg(row.ID).String()),
		row.Kind, row.FileName, a, pgconv.TimeFromPg(row.StartedAt), pgconv.TimeFromPg(row.UpdatedAt),
		int(row.CreatedCount), int(row.FailedCount), importlog.Status(row.Status))
}
