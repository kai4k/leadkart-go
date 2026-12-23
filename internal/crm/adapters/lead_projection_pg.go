package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// LeadProjectionPG writes the lead's list projections (last contacted, next follow-up) in a tenant
// transaction, joining the caller's when ctx carries one.
type LeadProjectionPG struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewLeadProjectionPG wires the projection writer.
func NewLeadProjectionPG(pool *pgxpool.Pool, tx *pg.Transactor) *LeadProjectionPG {
	return &LeadProjectionPG{tx: tx, q: db.New(pool)}
}

var _ command.LeadProjection = (*LeadProjectionPG)(nil)

// SetLastContacted satisfies [command.LeadProjection].
func (p *LeadProjectionPG) SetLastContacted(ctx context.Context, tenantID tenancy.ID, leadID crmlead.ID, loggedAt time.Time) error {
	tid, err := pgconv.ParseUUID("crm lead projection: tenant id", tenantID.String())
	if err != nil {
		return err
	}
	lid, err := pgconv.ParseUUID("crm lead projection: lead id", leadID.String())
	if err != nil {
		return err
	}
	return p.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		if err := p.q.WithTx(tx).SetLeadLastContacted(ctx, db.SetLeadLastContactedParams{TenantID: tid, LeadID: lid, LoggedAt: pgconv.PgRequiredTimestamp(loggedAt)}); err != nil {
			return fmt.Errorf("crm lead projection: last contacted: %w", err)
		}
		return nil
	})
}

// RecomputeNextFollowUp satisfies [command.LeadProjection].
func (p *LeadProjectionPG) RecomputeNextFollowUp(ctx context.Context, tenantID tenancy.ID, leadID crmlead.ID) error {
	tid, err := pgconv.ParseUUID("crm lead projection: tenant id", tenantID.String())
	if err != nil {
		return err
	}
	lid, err := pgconv.ParseUUID("crm lead projection: lead id", leadID.String())
	if err != nil {
		return err
	}
	return p.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		if err := p.q.WithTx(tx).RecomputeLeadNextFollowUp(ctx, db.RecomputeLeadNextFollowUpParams{TenantID: tid, LeadID: lid}); err != nil {
			return fmt.Errorf("crm lead projection: next follow-up: %w", err)
		}
		return nil
	})
}
