package adapters

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ReminderLeadOwnerPG writes the owner of a lead onto its pending reminders, in a tenant transaction (joining the
// caller's when ctx carries one). Reminders and leads are one module and one schema, and the column is a read-model
// projection (not reminder state), so the lead's pending reminders are updated in one statement.
type ReminderLeadOwnerPG struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewReminderLeadOwnerPG wires the projection writer.
func NewReminderLeadOwnerPG(pool *pgxpool.Pool, tx *pg.Transactor) *ReminderLeadOwnerPG {
	return &ReminderLeadOwnerPG{tx: tx, q: db.New(pool)}
}

var _ command.ReminderLeadOwnerProjection = (*ReminderLeadOwnerPG)(nil)

// ProjectLeadOwner satisfies [command.ReminderLeadOwnerProjection].
func (p *ReminderLeadOwnerPG) ProjectLeadOwner(ctx context.Context, tenantID tenant.ID, leadID crmlead.ID) error {
	tid, err := pgconv.ParseUUID("crm reminder lead owner: tenant id", tenantID.String())
	if err != nil {
		return err
	}
	lid, err := pgconv.ParseUUID("crm reminder lead owner: lead id", leadID.String())
	if err != nil {
		return err
	}
	return p.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := p.q.WithTx(tx).ProjectLeadOwnerOnPendingReminders(ctx, db.ProjectLeadOwnerOnPendingRemindersParams{TenantID: tid, LeadID: lid}); err != nil {
			return fmt.Errorf("crm reminder lead owner: project: %w", err)
		}
		return nil
	})
}
