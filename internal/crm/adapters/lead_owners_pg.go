package adapters

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// LeadOwners answers which members hold leads now (are the assignee of at least one): the
// people whose customers an order is credited to. Read-only, in a tenant transaction (RLS binds
// as well as the tenant predicate); another module reaches it only through a port bound at the
// composition root (the sales targets' people).
type LeadOwners struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewLeadOwners wires the reader.
func NewLeadOwners(pool *pgxpool.Pool, tx *pg.Transactor) *LeadOwners {
	return &LeadOwners{tx: tx, q: db.New(pool)}
}

// Holding returns the members (of the ones asked) a lead is assigned to: one statement, one
// index probe per member.
func (r *LeadOwners) Holding(ctx context.Context, tenantID tenant.ID, members []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(members) == 0 {
		return out, nil
	}
	tid, err := pgconv.ParseUUID("crm lead owners: tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	ms, err := pgconv.ParseUUIDs("crm lead owners: member id", members)
	if err != nil {
		return nil, err
	}
	err = r.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListMembersHoldingLeads(ctx, db.ListMembersHoldingLeadsParams{MemberIds: ms, TenantID: tid})
		if qerr != nil {
			return fmt.Errorf("crm lead owners: %w", qerr)
		}
		for _, m := range rows {
			out[pgconv.UUIDFromPg(m).String()] = true
		}
		return nil
	})
	return out, err
}
