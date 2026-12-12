package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/platform/adapters/db"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadcredit"
)

// LeadCreditRepository is the pgx/sqlc implementation of
// [leadcredit.Repository]. Optimistic concurrency via the explicit version
// column (ADR 0059).
//
// Tenancy (ADR 0062): the GUC binds from an EXPLICIT tenantID (the
// GetByTenant param or l.TenantID()), never from ctx — so this repo opens its
// own tenant tx via WithinTxPgxTenant, not the TxScopeTenant scope enum
// (TestArch_RepoTenantScopedReadsUseTxScopeTenant keys its exemption on this
// note). The lc_* RLS policies (tenant_id = current_tenant() OR is_platform())
// gate per-tenant access. Cross-tenant work (forwarder, support tooling) uses
// a platform-scoped transactor higher up.
type LeadCreditRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewLeadCreditRepository wires the repository.
//
//nolint:revive // factory shape mirrors siblings
func NewLeadCreditRepository(pool *pgxpool.Pool, tx *pg.Transactor) *LeadCreditRepository {
	return &LeadCreditRepository{pool: pool, tx: tx, q: db.New(pool)}
}

// GetByTenant satisfies [leadcredit.Repository]. Tenant-scoped read; GUC
// binds from the explicit tenantID (ADR 0062). Joins any UoW tx in ctx.
func (r *LeadCreditRepository) GetByTenant(ctx context.Context, id leadcredit.TenantID) (*leadcredit.LeadCredit, error) {
	tid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, fmt.Errorf("lead credit repo: parse tenant id: %w", err)
	}
	// lc_select admits via tenant_id = current_tenant() (or the UoW's platform scope).
	var out *leadcredit.LeadCredit
	err = r.runInTx(ctx, id, func(ctx context.Context, tx pgx.Tx) error {
		got, err := loadCredit(ctx, r.q.WithTx(tx), tid)
		out = got
		return err
	})
	return out, err
}

// Add satisfies [leadcredit.Repository]: the tenant's first row. ON CONFLICT DO NOTHING
// matching 0 rows means a concurrent Add won: [leadcredit.ErrConflict], nothing written, and
// the transaction stays usable. Events drain to the outbox only after the row is stored. GUC
// binds from l.TenantID() when outside a UoW tx (ADR 0062).
func (r *LeadCreditRepository) Add(ctx context.Context, l *leadcredit.LeadCredit) error {
	tid, err := uuid.Parse(l.TenantID().String())
	if err != nil {
		return fmt.Errorf("lead credit repo: parse tenant id: %w", err)
	}
	return r.runInTx(ctx, l.TenantID(), func(ctx context.Context, tx pgx.Tx) error {
		added, err := r.q.WithTx(tx).InsertLeadCredit(ctx, db.InsertLeadCreditParams{
			TenantID:  pgconv.PgUUID(tid),
			Balance:   l.Balance(),
			CreatedAt: pgconv.PgRequiredTimestamp(l.CreatedAt()),
			UpdatedAt: pgconv.PgRequiredTimestamp(l.UpdatedAt()),
		})
		if err != nil {
			return fmt.Errorf("lead credit repo: insert: %w", err)
		}
		if added == 0 {
			return leadcredit.ErrConflict
		}
		return drainCreditEvents(ctx, tx, tid, l)
	})
}

// UpdateByID satisfies [leadcredit.Repository]. It loads the row (no lock: optimistic
// concurrency, ADR 0059), runs updateFn, and on (true, nil) writes under WHERE version =
// $loaded; 0 rows is [leadcredit.ErrConflict] and nothing is written or drained.
func (r *LeadCreditRepository) UpdateByID(ctx context.Context, id leadcredit.TenantID, updateFn func(*leadcredit.LeadCredit) (bool, error)) error {
	tid, err := uuid.Parse(id.String())
	if err != nil {
		return fmt.Errorf("lead credit repo: parse tenant id: %w", err)
	}
	return r.runInTx(ctx, id, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		l, err := loadCredit(ctx, q, tid)
		if err != nil {
			return err
		}
		loaded := l.Version()
		commit, err := updateFn(l)
		if err != nil {
			return err
		}
		if !commit {
			return nil
		}
		affected, err := q.UpdateLeadCreditWithVersion(ctx, db.UpdateLeadCreditWithVersionParams{
			NewBalance:      l.Balance(),
			ExpectedVersion: loaded,
			UpdatedAt:       pgconv.PgRequiredTimestamp(l.UpdatedAt()),
			TenantID:        pgconv.PgUUID(tid),
		})
		if err != nil {
			return fmt.Errorf("lead credit repo: update: %w", err)
		}
		if affected == 0 {
			return leadcredit.ErrConflict
		}
		return drainCreditEvents(ctx, tx, tid, l)
	})
}

// runInTx joins the UoW tx on ctx, else opens a tenant tx bound from the explicit tenant id.
func (r *LeadCreditRepository) runInTx(ctx context.Context, id leadcredit.TenantID, fn func(context.Context, pgx.Tx) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, id.String(), fn)
}

// loadCredit reads the tenant's row, or [leadcredit.ErrNotFound].
func loadCredit(ctx context.Context, q *db.Queries, tid uuid.UUID) (*leadcredit.LeadCredit, error) {
	row, err := q.GetLeadCredit(ctx, pgconv.PgUUID(tid))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, leadcredit.ErrNotFound
		}
		return nil, fmt.Errorf("lead credit repo: get: %w", err)
	}
	return leadcredit.UnmarshalFromDB(leadcredit.Snapshot{
		TenantID:  leadcredit.TenantID(pgconv.UUIDFromPg(row.TenantID).String()),
		Balance:   row.Balance,
		Version:   row.Version,
		CreatedAt: pgconv.TimeFromPg(row.CreatedAt),
		UpdatedAt: pgconv.TimeFromPg(row.UpdatedAt),
	}), nil
}

// drainCreditEvents writes the aggregate's AdjustedEvents to the outbox, stamped with its tenant.
func drainCreditEvents(ctx context.Context, tx pgx.Tx, tid uuid.UUID, l *leadcredit.LeadCredit) error {
	evs := l.PullEvents()
	if len(evs) == 0 {
		return nil
	}
	asAny := make([]any, len(evs))
	for i, e := range evs {
		asAny[i] = e
	}
	return drainEventsToOutbox(ctx, tx, tid, asAny)
}
