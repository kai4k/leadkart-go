package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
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

// ListPageByLead satisfies [calllog.Repository]: one keyset page, newest first.
func (r *CallLogRepository) ListPageByLead(ctx context.Context, tenantID tenant.ID, leadID crmlead.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[*calllog.CallLog], error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return pagination.Page[*calllog.CallLog]{}, fmt.Errorf("crm call_log repo: %w", err)
	}
	lid, err := pgconv.ParseUUID("lead id", leadID.String())
	if err != nil {
		return pagination.Page[*calllog.CallLog]{}, fmt.Errorf("crm call_log repo: %w", err)
	}
	return pg.KeysetPage(ctx, r.tx, tenancy.ID(tenantID), pageSize, pagination.ListCrmCallLogs,
		func(ctx context.Context, tx pgx.Tx, limit int32) ([]db.CrmCallLog, error) {
			return r.q.WithTx(tx).ListCallLogsPageByLead(ctx, db.ListCallLogsPageByLeadParams{
				TenantID: tid, LeadID: lid,
				CursorLoggedAt: pgconv.PgTimestamp(cursor.SortValue), CursorID: uuidParamOpt(cursor.ID), PageSize: limit,
			})
		},
		rowToCallLog,
		func(c *calllog.CallLog) pagination.Cursor {
			return pagination.Cursor{SortValue: c.LoggedAt(), ID: c.ID().String()}
		})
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
		ImportID:  uuidStringOrEmpty(row.ImportID),
		SourceKey: deref(row.SourceKey),
		ByName:    deref(row.ByName),
	})
}

// callKeyIndex is the unique index that stops two calls of a company sharing an import key.
const callKeyIndex = "uq_call_logs_source_key"

// AddMany satisfies [calllog.Repository]: the calls of one import chunk in ONE multi-row INSERT ... SELECT FROM
// unnest (InsertImportedCallLogs), joining the chunk's transaction when ctx carries one. An imported call records
// no event, so nothing drains.
func (r *CallLogRepository) AddMany(ctx context.Context, tenantID tenant.ID, calls []*calllog.CallLog) error {
	if len(calls) == 0 {
		return nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return fmt.Errorf("crm call_log repo: %w", err)
	}
	p := db.InsertImportedCallLogsParams{TenantID: tid}
	for _, c := range calls {
		if c.TenantID() != tenantID || c.ImportID() == "" {
			return fmt.Errorf("crm call_log repo: call %s is not an imported call of %s", c.ID(), tenantID)
		}
		imp, err := pgconv.ParseUUID("import id", c.ImportID())
		if err != nil {
			return fmt.Errorf("crm call_log repo: %w", err)
		}
		if p.ImportID.Valid && p.ImportID != imp {
			return errors.New("crm call_log repo: a chunk of one import")
		}
		p.ImportID = imp
		id, err := pgconv.ParseUUID("call id", c.ID().String())
		if err != nil {
			return fmt.Errorf("crm call_log repo: %w", err)
		}
		lead, err := pgconv.ParseUUID("lead id", c.LeadID().String())
		if err != nil {
			return fmt.Errorf("crm call_log repo: %w", err)
		}
		by, err := pgconv.ParseUUID("logged-by membership id", c.LoggedByMembershipID())
		if err != nil {
			return fmt.Errorf("crm call_log repo: %w", err)
		}
		p.Ids = append(p.Ids, id)
		p.LeadIds = append(p.LeadIds, lead)
		p.Outcomes = append(p.Outcomes, c.Outcome().String())
		p.Notes = append(p.Notes, c.Notes())
		p.LoggedByMembershipIds = append(p.LoggedByMembershipIds, by)
		p.LoggedAts = append(p.LoggedAts, pgconv.PgRequiredTimestamp(c.LoggedAt()))
		p.CreatedAts = append(p.CreatedAts, pgconv.PgRequiredTimestamp(c.CreatedAt()))
		p.SourceKeys = append(p.SourceKeys, c.SourceKey())
		p.ByNames = append(p.ByNames, c.ByName())
	}
	run := func(ctx context.Context, tx pgx.Tx) error {
		if err := r.q.WithTx(tx).InsertImportedCallLogs(ctx, p); err != nil {
			if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == pg.SQLStateUniqueViolation && pgErr.ConstraintName == callKeyIndex {
				return calllog.ErrSourceKeyTaken
			}
			return fmt.Errorf("crm call_log repo: insert many: %w", err)
		}
		return nil
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenantID.String(), run)
}

// ListIDsBySourceKeys satisfies [calllog.Repository]: the keys among keys some call of tenantID carries, each
// with its call id and import; it joins the transaction on ctx when there is one.
func (r *CallLogRepository) ListIDsBySourceKeys(ctx context.Context, tenantID tenant.ID, keys []string) (map[string]calllog.Keyed, error) {
	out := map[string]calllog.Keyed{}
	if len(keys) == 0 {
		return out, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("crm call_log repo: %w", err)
	}
	run := func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListCallLogIDsBySourceKeys(ctx, db.ListCallLogIDsBySourceKeysParams{TenantID: tid, Keys: keys})
		if err != nil {
			return fmt.Errorf("crm call_log repo: ids by source keys: %w", err)
		}
		for _, row := range rows {
			out[row.SourceKey] = calllog.Keyed{ID: calllog.ID(pgconv.UUIDFromPg(row.ID).String()), ImportID: pgconv.UUIDFromPg(row.ImportID)}
		}
		return nil
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return out, run(ctx, tx)
	}
	return out, r.tx.WithinTxPgxTenant(ctx, tenantID.String(), run)
}
