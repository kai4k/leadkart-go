package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ReportingHistoryPG is the pgx/sqlc-backed [membership.ReportingHistory] (ADR 0076 L12). The
// table is append-only and tenant-scoped (row-level security); every statement joins the
// caller's transaction when there is one, so a manager change and its row commit together.
type ReportingHistoryPG struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewReportingHistoryPG wires the store.
func NewReportingHistoryPG(pool *pgxpool.Pool, tx *pg.Transactor) *ReportingHistoryPG {
	if pool == nil || tx == nil {
		panic("adapters: NewReportingHistoryPG pool and transactor required")
	}
	return &ReportingHistoryPG{pool: pool, tx: tx, q: db.New(pool)}
}

var _ membership.ReportingHistory = (*ReportingHistoryPG)(nil)

func (r *ReportingHistoryPG) runInTxTenant(ctx context.Context, tenantID tenant.ID, fn func(ctx context.Context, tx pgx.Tx) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, tx)
	}
	return r.tx.WithinTxPgx(tenancy.WithID(ctx, tenancy.ID(tenantID.String())), pg.TxScopeTenant, fn)
}

// Append satisfies [membership.ReportingHistory]: every row of the call in ONE multi-row
// statement (INSERT ... SELECT FROM unnest; see sql/reporting_history.sql), so a bulk transfer
// or a bulk import's chunk is one round trip, in the caller's transaction.
func (r *ReportingHistoryPG) Append(ctx context.Context, changes ...membership.ReportingChange) error {
	if len(changes) == 0 {
		return nil
	}
	params, err := insertHistoryParams(changes)
	if err != nil {
		return err
	}
	err = r.runInTxTenant(ctx, changes[0].TenantID, func(ctx context.Context, tx pgx.Tx) error {
		return r.q.WithTx(tx).InsertReportingLineHistory(ctx, params)
	})
	if err != nil {
		return fmt.Errorf("reporting history: insert: %w", err)
	}
	return nil
}

// insertHistoryParams is the column arrays of one Append, one element per change, in order;
// an empty optional id is a NULL element. One call writes one company's rows.
func insertHistoryParams(changes []membership.ReportingChange) (db.InsertReportingLineHistoryParams, error) {
	tid, err := uuid.Parse(changes[0].TenantID.String())
	if err != nil {
		return db.InsertReportingLineHistoryParams{}, fmt.Errorf("reporting history: parse tenant id: %w", err)
	}
	n := len(changes)
	out := db.InsertReportingLineHistoryParams{
		TenantID: pgconv.PgUUID(tid), Ids: make([]pgtype.UUID, 0, n), MembershipIds: make([]pgtype.UUID, 0, n),
		PreviousManagerIds: make([]pgtype.UUID, 0, n), ManagerIds: make([]pgtype.UUID, 0, n), ChangedBys: make([]pgtype.UUID, 0, n),
		ActOperatorIds: make([]pgtype.UUID, 0, n), Reasons: make([]string, 0, n), BatchIds: make([]pgtype.UUID, 0, n),
		ChangedAts: make([]pgtype.Timestamptz, 0, n),
	}
	for _, c := range changes {
		if c.TenantID != changes[0].TenantID {
			return db.InsertReportingLineHistoryParams{}, fmt.Errorf("reporting history: one call writes one company's rows (got %s and %s)", changes[0].TenantID, c.TenantID)
		}
		member, err := uuid.Parse(c.MembershipID.String())
		if err != nil {
			return db.InsertReportingLineHistoryParams{}, fmt.Errorf("reporting history: parse member id: %w", err)
		}
		var optional [5]pgtype.UUID
		for i, raw := range []string{c.PreviousManagerID.String(), c.ManagerID.String(), c.ChangedBy.String(), c.OperatorPersonID.String(), c.BatchID} {
			if optional[i], err = optionalUUID("reporting history id", raw); err != nil {
				return db.InsertReportingLineHistoryParams{}, fmt.Errorf("reporting history: %w", err)
			}
		}
		out.Ids = append(out.Ids, pgconv.PgUUID(ids.NewV7()))
		out.MembershipIds = append(out.MembershipIds, pgconv.PgUUID(member))
		out.PreviousManagerIds = append(out.PreviousManagerIds, optional[0])
		out.ManagerIds = append(out.ManagerIds, optional[1])
		out.ChangedBys = append(out.ChangedBys, optional[2])
		out.ActOperatorIds = append(out.ActOperatorIds, optional[3])
		out.BatchIds = append(out.BatchIds, optional[4])
		out.Reasons = append(out.Reasons, c.Reason)
		out.ChangedAts = append(out.ChangedAts, pgconv.PgRequiredTimestamp(c.ChangedAt))
	}
	return out, nil
}

// ListForMember satisfies [membership.ReportingHistory].
func (r *ReportingHistoryPG) ListForMember(ctx context.Context, tenantID tenant.ID, id membership.ID, beforeAt time.Time, beforeID string, limit int) ([]membership.ReportingChange, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("reporting history: parse tenant id: %w", err)
	}
	mid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, fmt.Errorf("reporting history: parse member id: %w", err)
	}
	before, err := uuid.Parse(beforeID)
	if err != nil {
		return nil, fmt.Errorf("reporting history: parse boundary id: %w", err)
	}
	if limit <= 0 {
		return nil, fmt.Errorf("reporting history: limit must be positive (got %d)", limit)
	}
	var rows []db.IdentityReportingLineHistory
	err = r.runInTxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		var qerr error
		rows, qerr = r.q.WithTx(tx).ListReportingLineHistoryForMember(ctx, db.ListReportingLineHistoryForMemberParams{
			TenantID: pgconv.PgUUID(tid), MembershipID: pgconv.PgUUID(mid),
			BeforeChangedAt: pgconv.PgRequiredTimestamp(beforeAt), BeforeID: pgconv.PgUUID(before),
			Limit: int32(limit), //nolint:gosec // page_size is capped at 200 by the caller
		})
		return qerr
	})
	if err != nil {
		return nil, fmt.Errorf("reporting history: list: %w", err)
	}
	out := make([]membership.ReportingChange, 0, len(rows))
	for _, row := range rows {
		out = append(out, membership.ReportingChange{
			ID: pgconv.UUIDFromPg(row.ID).String(), TenantID: tenant.ID(pgconv.UUIDFromPg(row.TenantID).String()),
			MembershipID:      membership.ID(pgconv.UUIDFromPg(row.MembershipID).String()),
			PreviousManagerID: idOrZero[membership.ID](row.PreviousManagerID),
			ManagerID:         idOrZero[membership.ID](row.ManagerID),
			ChangedBy:         idOrZero[membership.ID](row.ChangedByMembershipID),
			OperatorPersonID:  idOrZero[person.ID](row.ActOperatorID),
			Reason:            row.Reason, BatchID: stringOrEmpty(row.BatchID), ChangedAt: pgconv.TimeFromPg(row.ChangedAt),
		})
	}
	return out, nil
}

// idOrZero reads a nullable uuid column as a typed id; NULL is the zero id.
func idOrZero[T ~string](p pgtype.UUID) T {
	if !p.Valid {
		return ""
	}
	return T(pgconv.UUIDFromPg(p).String())
}

func stringOrEmpty(p pgtype.UUID) string { return idOrZero[string](p) }
