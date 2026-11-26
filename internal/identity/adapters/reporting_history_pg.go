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

// Append satisfies [membership.ReportingHistory].
func (r *ReportingHistoryPG) Append(ctx context.Context, changes ...membership.ReportingChange) error {
	if len(changes) == 0 {
		return nil
	}
	params := make([]db.InsertReportingLineHistoryParams, 0, len(changes))
	for _, c := range changes {
		if c.TenantID != changes[0].TenantID {
			return fmt.Errorf("reporting history: one call writes one company's rows (got %s and %s)", changes[0].TenantID, c.TenantID)
		}
		p, err := insertHistoryParams(c)
		if err != nil {
			return err
		}
		params = append(params, p)
	}
	// one transaction for the whole call, so the rows of a bulk transfer land together
	err := r.runInTxTenant(ctx, changes[0].TenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		for _, p := range params {
			if err := q.InsertReportingLineHistory(ctx, p); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("reporting history: insert: %w", err)
	}
	return nil
}

func insertHistoryParams(c membership.ReportingChange) (db.InsertReportingLineHistoryParams, error) {
	tid, err := uuid.Parse(c.TenantID.String())
	if err != nil {
		return db.InsertReportingLineHistoryParams{}, fmt.Errorf("reporting history: parse tenant id: %w", err)
	}
	member, err := uuid.Parse(c.MembershipID.String())
	if err != nil {
		return db.InsertReportingLineHistoryParams{}, fmt.Errorf("reporting history: parse member id: %w", err)
	}
	out := db.InsertReportingLineHistoryParams{
		ID: pgconv.PgUUID(ids.NewV7()), TenantID: pgconv.PgUUID(tid), MembershipID: pgconv.PgUUID(member),
		Reason: c.Reason, ChangedAt: pgconv.PgRequiredTimestamp(c.ChangedAt),
	}
	for _, f := range []struct {
		raw string
		dst *pgtype.UUID
	}{
		{c.PreviousManagerID.String(), &out.PreviousManagerID},
		{c.ManagerID.String(), &out.ManagerID},
		{c.ChangedBy.String(), &out.ChangedByMembershipID},
		{c.OperatorPersonID.String(), &out.ActOperatorID},
		{c.BatchID, &out.BatchID},
	} {
		if f.raw == "" {
			continue
		}
		id, perr := uuid.Parse(f.raw)
		if perr != nil {
			return db.InsertReportingLineHistoryParams{}, fmt.Errorf("reporting history: parse id %q: %w", f.raw, perr)
		}
		*f.dst = pgconv.PgUUID(id)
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
