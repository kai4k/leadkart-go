// member_names_pg.go — pg-backed [query.MemberNameReader].

package adapters

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// MemberNamesPG implements [query.MemberNameReader] under the TENANT scope (RLS on
// identity.tenant_memberships, and the tenant is bound again in the SQL).
type MemberNamesPG struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewMemberNamesPG wires the adapter.
func NewMemberNamesPG(pool *pgxpool.Pool, tx *pg.Transactor) *MemberNamesPG {
	if pool == nil || tx == nil {
		panic("adapters: NewMemberNamesPG pool and transactor required")
	}
	return &MemberNamesPG{tx: tx, q: db.New(pool)}
}

var _ query.MemberNameReader = (*MemberNamesPG)(nil)

// NamesOf satisfies [query.MemberNameReader].
func (n *MemberNamesPG) NamesOf(ctx context.Context, tenantID tenant.ID, ids []membership.ID) ([]query.MemberName, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("member names: tenant id: %w", err)
	}
	asked := make([]pgtype.UUID, 0, len(ids))
	for _, id := range ids {
		u, perr := uuid.Parse(id.String())
		if perr != nil {
			return nil, fmt.Errorf("member names: id %q: %w", id, perr)
		}
		asked = append(asked, pgconv.PgUUID(u))
	}
	var out []query.MemberName
	err = n.tx.WithinTxPgx(tenancy.WithID(ctx, tenancy.ID(tenantID.String())), pg.TxScopeTenant, func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := n.q.WithTx(tx).ListMemberNames(ctx, db.ListMemberNamesParams{TenantID: pgconv.PgUUID(tid), Ids: asked})
		if qerr != nil {
			return qerr
		}
		out = make([]query.MemberName, 0, len(rows))
		for _, r := range rows {
			out = append(out, query.MemberName{
				ID:          pgconv.UUIDFromPg(r.MembershipID).String(),
				DisplayName: person.JoinName(r.FirstName, r.LastName),
				Status:      r.Status,
			})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("member names: %w", err)
	}
	return out, nil
}
