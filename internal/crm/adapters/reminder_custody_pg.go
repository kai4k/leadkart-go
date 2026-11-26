package adapters

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/app/jobs"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ReminderCustodyPG is the pgx/sqlc-backed [jobs.CustodyStore] (ADR 0076 L4). The holders read runs
// cross-tenant under TxScopePlatform (one query instead of one per company); each write runs
// under its own company's tenant scope, so RLS binds the update.
type ReminderCustodyPG struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewReminderCustodyPG wires the store.
func NewReminderCustodyPG(pool *pgxpool.Pool, tx *pg.Transactor) *ReminderCustodyPG {
	return &ReminderCustodyPG{tx: tx, q: db.New(pool)}
}

var _ jobs.CustodyStore = (*ReminderCustodyPG)(nil)

// PendingHolders satisfies [jobs.CustodyStore].
func (s *ReminderCustodyPG) PendingHolders(ctx context.Context) ([]jobs.PendingHolder, error) {
	var out []jobs.PendingHolder
	err := s.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := s.q.WithTx(tx).ListPendingReminderHolders(ctx)
		if err != nil {
			return fmt.Errorf("crm reminder custody: list holders: %w", err)
		}
		out = make([]jobs.PendingHolder, 0, len(rows))
		for _, row := range rows {
			out = append(out, jobs.PendingHolder{
				TenantID:    tenant.ID(pgconv.UUIDFromPg(row.TenantID).String()),
				Assignee:    pgconv.UUIDFromPg(row.AssignedToMembershipID).String(),
				Responsible: uuidStringOrEmpty(row.ResponsibleMembershipID),
			})
		}
		return nil
	})
	return out, err
}

// SetResponsible satisfies [jobs.CustodyStore]. It runs in a [pg.TxScopeTenant] transaction bound
// to the company, so RLS confines the update to that company's rows.
func (s *ReminderCustodyPG) SetResponsible(ctx context.Context, tenantID tenant.ID, assignee, responsible string) (int, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return 0, fmt.Errorf("crm reminder custody: parse tenant id %q: %w", tenantID, err)
	}
	who, err := uuid.Parse(assignee)
	if err != nil {
		return 0, fmt.Errorf("crm reminder custody: parse assignee %q: %w", assignee, err)
	}
	var n int64
	err = s.tx.WithinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		var uerr error
		n, uerr = s.q.WithTx(tx).SetPendingRemindersResponsible(ctx, db.SetPendingRemindersResponsibleParams{
			Responsible: uuidParamOpt(responsible),
			TenantID:    pgconv.PgUUID(tid),
			Assignee:    pgconv.PgUUID(who),
		})
		return uerr
	})
	if err != nil {
		return 0, fmt.Errorf("crm reminder custody: set responsible: %w", err)
	}
	return int(n), nil
}
