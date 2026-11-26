// role_holders_pg.go — pg-backed [query.RoleHolderCounter].

package adapters

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// RoleHoldersPG implements [query.RoleHolderCounter] under the TENANT scope (RLS on
// identity.role_assignments, and the tenant is bound again in the SQL).
type RoleHoldersPG struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewRoleHoldersPG wires the adapter.
func NewRoleHoldersPG(pool *pgxpool.Pool, tx *pg.Transactor) *RoleHoldersPG {
	if pool == nil || tx == nil {
		panic("adapters: NewRoleHoldersPG pool and transactor required")
	}
	return &RoleHoldersPG{tx: tx, q: db.New(pool)}
}

var _ query.RoleHolderCounter = (*RoleHoldersPG)(nil)

// CountActiveHolders satisfies [query.RoleHolderCounter]: one grouped read.
func (h *RoleHoldersPG) CountActiveHolders(ctx context.Context, tenantID tenant.ID) (map[role.ID]int, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("role holders: tenant id: %w", err)
	}
	var out map[role.ID]int
	err = h.tx.WithinTxPgx(tenancy.WithID(ctx, tenancy.ID(tenantID.String())), pg.TxScopeTenant, func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := h.q.WithTx(tx).CountActiveHoldersByRole(ctx, pgconv.PgUUID(tid))
		if qerr != nil {
			return qerr
		}
		out = make(map[role.ID]int, len(rows))
		for _, r := range rows {
			out[role.ID(pgconv.UUIDFromPg(r.RoleID).String())] = int(r.Holders)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("role holders: %w", err)
	}
	return out, nil
}
