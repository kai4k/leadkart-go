package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// CallLogRepository is the pgx/sqlc-backed implementation of
// [calllog.Repository]. Tenant-scoped — every read + write runs under
// [pg.TxScopeTenant]. GUC bound from explicit tenantID per ADR 0062
// (TDL canon).
type CallLogRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewCallLogRepository wires the repository.
func NewCallLogRepository(pool *pgxpool.Pool, tx *pg.Transactor) *CallLogRepository {
	return &CallLogRepository{pool: pool, tx: tx, q: db.New(pool)}
}

// Add satisfies [calllog.Repository]. Drains events into the outbox in
// the same tx; joins a surrounding UoW when ctx carries one. The
// aggregate carries its own TenantID — the GUC is bound from
// c.TenantID() (TDL canon per ADR 0062).
func (r *CallLogRepository) Add(ctx context.Context, c *calllog.CallLog) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.addOnTx(ctx, tx, c)
	}
	return r.tx.WithinTxPgxTenant(ctx, c.TenantID().String(), func(ctx context.Context, tx pgx.Tx) error {
		return r.addOnTx(ctx, tx, c)
	})
}

func (r *CallLogRepository) addOnTx(ctx context.Context, tx pgx.Tx, c *calllog.CallLog) error {
	q := r.q.WithTx(tx)
	cid, err := uuid.Parse(c.ID().String())
	if err != nil {
		return fmt.Errorf("crm call_log repo: parse id %q: %w", c.ID(), err)
	}
	tid, err := uuid.Parse(c.TenantID().String())
	if err != nil {
		return fmt.Errorf("crm call_log repo: parse tenant id %q: %w", c.TenantID(), err)
	}
	lid, err := uuid.Parse(c.LeadID().String())
	if err != nil {
		return fmt.Errorf("crm call_log repo: parse lead id %q: %w", c.LeadID(), err)
	}
	loggedByID, err := uuid.Parse(c.LoggedByMembershipID())
	if err != nil {
		return fmt.Errorf("crm call_log repo: parse logged_by membership id %q: %w", c.LoggedByMembershipID(), err)
	}
	window := c.CallbackWindow()
	if err := q.InsertCallLog(ctx, db.InsertCallLogParams{
		ID:                    pgconv.PgUUID(cid),
		TenantID:              pgconv.PgUUID(tid),
		LeadID:                pgconv.PgUUID(lid),
		Outcome:               c.Outcome().String(),
		Notes:                 c.Notes(),
		LoggedByMembershipID:  pgconv.PgUUID(loggedByID),
		LoggedAt:              pgconv.PgRequiredTimestamp(c.LoggedAt()),
		CreatedAt:             pgconv.PgRequiredTimestamp(c.CreatedAt()),
		CallbackWindowStartAt: pgconv.PgTimestamp(window.Start),
		CallbackWindowEndAt:   pgconv.PgTimestamp(window.End),
	}); err != nil {
		return fmt.Errorf("crm call_log repo: insert: %w", err)
	}
	return drainCallLogEvents(ctx, tx, c, tid)
}

// GetByID satisfies [calllog.Repository]. Tenant-scoped read — GUC
// bound from the explicit tenantID parameter (TDL canon per ADR 0062).
func (r *CallLogRepository) GetByID(ctx context.Context, tenantID tenant.ID, id calllog.ID) (*calllog.CallLog, error) {
	cid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, fmt.Errorf("crm call_log repo: parse id %q: %w", id, err)
	}
	var out *calllog.CallLog
	err = r.tx.WithinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		row, err := q.GetCallLogByID(ctx, pgconv.PgUUID(cid))
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return calllog.ErrNotFound
			}
			return fmt.Errorf("crm call_log repo: get: %w", err)
		}
		out = rowToCallLog(row)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListByLead satisfies [calllog.Repository]. Tenant-scoped read — GUC
// bound from the explicit tenantID parameter.
func (r *CallLogRepository) ListByLead(ctx context.Context, tenantID tenant.ID, leadID crmlead.ID) ([]*calllog.CallLog, error) {
	lid, err := uuid.Parse(leadID.String())
	if err != nil {
		return nil, fmt.Errorf("crm call_log repo: parse lead id %q: %w", leadID, err)
	}
	var out []*calllog.CallLog
	err = r.tx.WithinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		rows, err := q.ListCallLogsByLead(ctx, pgconv.PgUUID(lid))
		if err != nil {
			return fmt.Errorf("crm call_log repo: list by lead: %w", err)
		}
		out = make([]*calllog.CallLog, 0, len(rows))
		for _, row := range rows {
			out = append(out, rowToCallLog(row))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListPageByLead satisfies [calllog.Repository]: one keyset page, newest first.
func (r *CallLogRepository) ListPageByLead(ctx context.Context, tenantID tenant.ID, leadID crmlead.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[*calllog.CallLog], error) {
	lid, err := uuid.Parse(leadID.String())
	if err != nil {
		return pagination.Page[*calllog.CallLog]{}, fmt.Errorf("crm call_log repo: parse lead id %q: %w", leadID, err)
	}
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return pagination.Page[*calllog.CallLog]{}, fmt.Errorf("crm call_log repo: parse tenant id %q: %w", tenantID, err)
	}
	clamped := pagination.ClampPageSize(pageSize)
	var items []*calllog.CallLog
	err = r.tx.WithinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListCallLogsPageByLead(ctx, db.ListCallLogsPageByLeadParams{
			TenantID:       pgconv.PgUUID(tid),
			LeadID:         pgconv.PgUUID(lid),
			CursorLoggedAt: pgconv.PgTimestamp(cursor.SortValue),
			CursorID:       uuidParamOpt(cursor.ID),
			PageSize:       int32(clamped) + 1, //nolint:gosec // clamped ≤ 200 by ClampPageSize
		})
		if qerr != nil {
			return fmt.Errorf("crm call_log repo: list page by lead: %w", qerr)
		}
		items = make([]*calllog.CallLog, 0, len(rows))
		for _, row := range rows {
			items = append(items, rowToCallLog(row))
		}
		return nil
	})
	if err != nil {
		return pagination.Page[*calllog.CallLog]{}, err
	}
	return pagination.BuildPage(items, clamped, func(c *calllog.CallLog) pagination.Cursor {
		return pagination.Cursor{SortValue: c.LoggedAt(), ID: c.ID().String()}
	}), nil
}

func drainCallLogEvents(ctx context.Context, tx pgx.Tx, c *calllog.CallLog, tenant uuid.UUID) error {
	evs := c.PullEvents()
	if len(evs) == 0 {
		return nil
	}
	asAny := make([]any, len(evs))
	for i, e := range evs {
		asAny[i] = e
	}
	mapped, err := mapDomainEvents(asAny)
	if err != nil {
		return fmt.Errorf("crm call_log repo: map events: %w", err)
	}
	return writeOutboxEvents(ctx, tx, tenant, mapped)
}

func rowToCallLog(row db.CrmCallLog) *calllog.CallLog {
	outcome := calllog.Outcome(row.Outcome)
	return calllog.UnmarshalFromDB(calllog.Snapshot{
		ID:                   calllog.ID(pgconv.UUIDFromPg(row.ID).String()),
		TenantID:             tenant.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		LeadID:               crmlead.ID(pgconv.UUIDFromPg(row.LeadID).String()),
		Outcome:              outcome,
		Notes:                row.Notes,
		LoggedByMembershipID: pgconv.UUIDFromPg(row.LoggedByMembershipID).String(),
		LoggedAt:             pgconv.TimeFromPg(row.LoggedAt),
		CreatedAt:            pgconv.TimeFromPg(row.CreatedAt),
		CallbackWindow: calllog.CallbackWindow{
			Start: pgconv.TimeFromPg(row.CallbackWindowStartAt),
			End:   pgconv.TimeFromPg(row.CallbackWindowEndAt),
		},
	})
}
