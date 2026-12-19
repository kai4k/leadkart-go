// audit_reader_pg.go — pg-backed [audit.Reader] (ADR 0047 boundary).
// Consumer-side interface: internal/common/audit/reader.go.

package adapters

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
)

//go:generate go run ./auditsqlgen/gen

// AuditReaderPG implements [audit.Reader] over Postgres. All queries run
// under [pg.TxScopePlatform] — the audit table has no RLS; the HTTP
// boundary enforces authorisation.
type AuditReaderPG struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewAuditReaderPG wires the reader. Panics on nil pool or nil tx.
func NewAuditReaderPG(pool *pgxpool.Pool, tx *pg.Transactor) *AuditReaderPG {
	if pool == nil {
		panic("adapters: NewAuditReaderPG pool required")
	}
	if tx == nil {
		panic("adapters: NewAuditReaderPG transactor required")
	}
	return &AuditReaderPG{pool: pool, tx: tx, q: db.New(pool)}
}

var _ audit.Reader = (*AuditReaderPG)(nil)

// ListByTenant returns up to limit entries of tenantID's feed that match f, newest first, and, when the
// read stopped at the list scan budget before the feed ended, the position to resume after.
//
// The ids come first: a record filter reads the rows naming those records (bounded by what at most 20
// records have), else a budgeted walk of the narrowest time index the filter has: one person's, one
// module's or the company's. The rows are then read by id (the log is append-only).
func (r *AuditReaderPG) ListByTenant(
	ctx context.Context,
	tenantID uuid.UUID,
	f audit.TenantFilter,
	before time.Time,
	beforeID uuid.UUID,
	limit int32,
) ([]audit.Entry, *audit.Position, error) {
	// the walks start at the upper date bound, so a page never steps over rows the filter cannot keep
	if !f.To.IsZero() && f.To.Before(before) {
		before, beforeID = f.To, uuid.Nil
	}
	var entries []audit.Entry
	var resume *audit.Position
	err := r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		actor := pgtype.UUID{}
		if f.ActorMembershipID != uuid.Nil {
			people, err := q.GetAuditActorPerson(ctx, db.GetAuditActorPersonParams{
				MembershipID: pgconv.PgUUID(f.ActorMembershipID), TenantID: pgconv.PgUUID(tenantID),
			})
			if err != nil {
				return fmt.Errorf("resolve actor: %w", err)
			}
			if len(people) == 0 {
				return nil // not a member of this company: it matches nothing
			}
			actor = people[0]
		}
		ids, stop, err := tenantEventIDs(ctx, tx, q, tenantID, f, actor, before, beforeID, limit)
		if err != nil || len(ids) == 0 {
			resume = stop
			return err
		}
		rows, err := q.ListAuditEventsByIDs(ctx, db.ListAuditEventsByIDsParams{TenantID: pgconv.PgUUID(tenantID), Ids: ids})
		if err != nil {
			return fmt.Errorf("read rows: %w", err)
		}
		// The statement answers in no order; the page is in the order its ids were picked.
		rank := make(map[[16]byte]int, len(ids))
		for i, pick := range ids {
			rank[pick.Bytes] = i
		}
		slices.SortFunc(rows, func(a, b db.ListAuditEventsByIDsRow) int { return cmp.Compare(rank[a.ID.Bytes], rank[b.ID.Bytes]) })
		entries, resume = rowsToEntries(rows), stop
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("audit reader: list by tenant: %w", err)
	}
	return entries, resume, nil
}

// tenantEventIDs picks the ids of one page of the company feed (see [AuditReaderPG.ListByTenant]).
func tenantEventIDs(
	ctx context.Context, tx pgx.Tx, q *db.Queries, tenantID uuid.UUID, f audit.TenantFilter, actor pgtype.UUID,
	before time.Time, beforeID uuid.UUID, limit int32,
) ([]pgtype.UUID, *audit.Position, error) {
	modules := f.Modules
	if modules == nil {
		modules = []string{} // a NULL array would make cardinality NULL and match nothing
	}
	var fromAt, toAt pgtype.Timestamptz
	if !f.From.IsZero() {
		fromAt = pgconv.PgRequiredTimestamp(f.From)
	}
	if !f.To.IsZero() {
		toAt = pgconv.PgRequiredTimestamp(f.To)
	}
	at, id := pgconv.PgRequiredTimestamp(before), pgconv.PgUUID(beforeID)
	budget := int32(pagination.ScanBudget)

	if len(f.RecordIDs) > 0 {
		// Custom plans: a record may hold ten rows or ten thousand, and only the value says which.
		if err := pg.SetCustomPlansOnTx(ctx, tx); err != nil {
			return nil, nil, err
		}
		type pick struct {
			id pgtype.UUID
			at time.Time
		}
		var picks []pick
		for _, rid := range f.RecordIDs {
			rows, err := q.ListAuditEventIDsByRecord(ctx, db.ListAuditEventIDsByRecordParams{
				TenantID: pgconv.PgUUID(tenantID), Record: pgconv.PgUUID(rid), Modules: modules, ActorPersonID: actor,
				FromAt: fromAt, ToAt: toAt, CursorAt: at, CursorID: id, PageSize: limit,
			})
			if err != nil {
				return nil, nil, fmt.Errorf("list by record: %w", err)
			}
			for _, row := range rows {
				picks = append(picks, pick{id: row.ID, at: pgconv.TimeFromPg(row.OccurredAtUtc)})
			}
		}
		// newest first; a row naming two asked records was answered twice and is kept once
		slices.SortFunc(picks, func(a, b pick) int {
			return cmp.Or(b.at.Compare(a.at), bytes.Compare(b.id.Bytes[:], a.id.Bytes[:]))
		})
		picks = slices.CompactFunc(picks, func(a, b pick) bool { return a.id == b.id })
		ids := make([]pgtype.UUID, 0, min(len(picks), int(limit)))
		for _, p := range picks[:min(len(picks), int(limit))] {
			ids = append(ids, p.id)
		}
		return ids, nil, nil
	}

	var rows []db.WalkAuditEventsByTenantRow
	var err error
	switch {
	case actor.Valid:
		var got []db.WalkAuditEventsByActorRow
		got, err = q.WalkAuditEventsByActor(ctx, db.WalkAuditEventsByActorParams{
			WalkTenant: pgconv.PgUUID(tenantID), ActorPersonID: actor, Modules: modules, FromAt: fromAt, ToAt: toAt,
			CursorAt: at, CursorID: id, HasResidual: true, ScanBudget: budget, PageSize: limit,
		})
		for _, x := range got {
			rows = append(rows, db.WalkAuditEventsByTenantRow(x))
		}
	case len(modules) == 1:
		var got []db.WalkAuditEventsByModuleRow
		got, err = q.WalkAuditEventsByModule(ctx, db.WalkAuditEventsByModuleParams{
			WalkTenant: pgconv.PgUUID(tenantID), Module: modules[0], FromAt: fromAt, ToAt: toAt,
			CursorAt: at, CursorID: id, HasResidual: true, ScanBudget: budget, PageSize: limit,
		})
		for _, x := range got {
			rows = append(rows, db.WalkAuditEventsByTenantRow(x))
		}
	default:
		rows, err = q.WalkAuditEventsByTenant(ctx, db.WalkAuditEventsByTenantParams{
			WalkTenant: pgconv.PgUUID(tenantID), Modules: modules, FromAt: fromAt, ToAt: toAt,
			CursorAt: at, CursorID: id, HasResidual: true, ScanBudget: budget, PageSize: limit,
		})
	}
	if err != nil {
		return nil, nil, fmt.Errorf("walk: %w", err)
	}
	walk := make([]pagination.WalkRow[audit.Position], 0, len(rows))
	for _, x := range rows {
		walk = append(walk, pagination.WalkRow[audit.Position]{
			Key:     audit.Position{At: pgconv.TimeFromPg(x.OccurredAtUtc), ID: pgconv.UUIDFromPg(x.ID)},
			Matched: x.Matched, IsLast: x.IsLast, Scanned: x.Scanned, N: x.N,
		})
	}
	keys, stop := pagination.ResolveWalk(walk, int(limit), pagination.ScanBudget)
	ids := make([]pgtype.UUID, 0, len(keys))
	for _, k := range keys {
		ids = append(ids, pgconv.PgUUID(k.ID))
	}
	return ids, stop, nil
}

// ListByUser returns up to limit entries for userID (JWT subject = person_id),
// keyset-paginated (occurred_at_utc DESC, id DESC).
func (r *AuditReaderPG) ListByUser(
	ctx context.Context,
	userID uuid.UUID,
	before time.Time,
	beforeID uuid.UUID,
	limit int32,
) ([]audit.Entry, error) {
	var rows []db.ListAuditEventsByIDsRow
	err := r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		out, qerr := r.q.WithTx(tx).ListAuditEventsByUserPage(ctx, db.ListAuditEventsByUserPageParams{
			UserID:         pgconv.PgUUID(userID),
			BeforeOccurred: pgconv.PgRequiredTimestamp(before),
			BeforeID:       pgconv.PgUUID(beforeID),
			Limit:          limit,
		})
		if qerr != nil {
			return qerr
		}
		for _, x := range out {
			rows = append(rows, db.ListAuditEventsByIDsRow(x))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("audit reader: list by user: %w", err)
	}
	return rowsToEntries(rows), nil
}

// ListPlatformAccess returns up to limit platform-access entries matching f,
// keyset-paginated (occurred_at_utc DESC, id DESC).
func (r *AuditReaderPG) ListPlatformAccess(
	ctx context.Context,
	f audit.AccessFilter,
	before time.Time,
	beforeID uuid.UUID,
	limit int32,
) ([]audit.Entry, error) {
	params := db.ListPlatformAccessPageParams{
		BeforeOccurred: pgconv.PgRequiredTimestamp(before),
		BeforeID:       pgconv.PgUUID(beforeID),
		Limit:          limit,
	}
	if f.OperatorID != uuid.Nil {
		params.OperatorID = pgconv.PgUUID(f.OperatorID)
	}
	if f.TenantID != uuid.Nil {
		params.TenantID = pgconv.PgUUID(f.TenantID)
	}
	if !f.From.IsZero() {
		params.FromAt = pgconv.PgRequiredTimestamp(f.From)
	}
	if !f.To.IsZero() {
		params.ToAt = pgconv.PgRequiredTimestamp(f.To)
	}
	var rows []db.ListAuditEventsByIDsRow
	err := r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		out, qerr := r.q.WithTx(tx).ListPlatformAccessPage(ctx, params)
		if qerr != nil {
			return qerr
		}
		for _, x := range out {
			rows = append(rows, db.ListAuditEventsByIDsRow(x))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("audit reader: list platform access: %w", err)
	}
	return rowsToEntries(rows), nil
}

func rowsToEntries(rows []db.ListAuditEventsByIDsRow) []audit.Entry {
	out := make([]audit.Entry, 0, len(rows))
	for _, r := range rows {
		e := audit.Entry{
			ID:            pgconv.UUIDFromPg(r.ID),
			Action:        r.Action,
			UserID:        pgconv.UUIDFromPg(r.UserID),
			TenantID:      pgconv.UUIDFromPg(r.TenantID),
			CorrelationID: pgconv.UUIDFromPg(r.CorrelationID),
			OccurredAtUTC: pgconv.TimeFromPg(r.OccurredAtUtc),
			Duration:      time.Duration(r.DurationMs) * time.Millisecond,
			Succeeded:     r.Succeeded,
			Payload:       r.Payload,
			ActOperatorID: pgconv.UUIDFromPg(r.ActOperatorID),
		}
		if r.FailureReason != nil {
			e.FailureReason = *r.FailureReason
		}
		out = append(out, e)
	}
	return out
}
