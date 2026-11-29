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
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// HoldingsReader is the pgx/sqlc implementation of [crmlead.HoldingsReader]: two counts under the
// tenant's row-level security, in a [pg.TxScopeTenant] transaction (GUC bound from the explicit
// tenantID, ADR 0062).
type HoldingsReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

var _ crmlead.HoldingsReader = (*HoldingsReader)(nil)

// NewHoldingsReader wires the reader.
func NewHoldingsReader(pool *pgxpool.Pool, tx *pg.Transactor) *HoldingsReader {
	return &HoldingsReader{tx: tx, q: db.New(pool)}
}

// HoldingsOf satisfies [crmlead.HoldingsReader].
func (r *HoldingsReader) HoldingsOf(ctx context.Context, tenantID tenant.ID, member string) (crmlead.Holdings, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return crmlead.Holdings{}, fmt.Errorf("crm holdings: parse tenant id %q: %w", tenantID, err)
	}
	mid, err := uuid.Parse(member)
	if err != nil {
		return crmlead.Holdings{}, fmt.Errorf("crm holdings: parse member id %q: %w", member, err)
	}
	out := crmlead.Holdings{LeadsByStage: map[string]int{}}
	err = r.tx.WithinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		rows, err := q.CountCrmLeadsByStageForAssignee(ctx, db.CountCrmLeadsByStageForAssigneeParams{TenantID: pgconv.PgUUID(tid), AssigneeMembershipID: pgconv.PgUUID(mid)})
		if err != nil {
			return fmt.Errorf("crm holdings: leads by stage: %w", err)
		}
		for _, row := range rows {
			out.LeadsByStage[row.Stage] = int(row.Leads)
		}
		n, err := q.CountPendingRemindersOnLeadsOf(ctx, db.CountPendingRemindersOnLeadsOfParams{TenantID: pgconv.PgUUID(tid), AssigneeMembershipID: pgconv.PgUUID(mid)})
		if err != nil {
			return fmt.Errorf("crm holdings: pending reminders: %w", err)
		}
		out.PendingReminders = int(n)
		last, err := q.LastLeadAssignedAtForAssignee(ctx, db.LastLeadAssignedAtForAssigneeParams{TenantID: pgconv.PgUUID(tid), AssigneeMembershipID: pgconv.PgUUID(mid)})
		if err != nil {
			return fmt.Errorf("crm holdings: last assignment: %w", err)
		}
		if len(last) > 0 {
			out.LastAssignedAt = pgconv.TimeFromPg(last[0])
		}
		return nil
	})
	return out, err
}
