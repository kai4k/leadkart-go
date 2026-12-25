// member_roles_pg.go — pg-backed [query.MemberRolesReader].
package adapters

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// MemberRolesPG implements [query.MemberRolesReader] under the TENANT scope (RLS, and the tenant is
// bound again in the SQL): two reads, members then their roles; the rank is the handler's.
type MemberRolesPG struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewMemberRolesPG wires the adapter.
func NewMemberRolesPG(pool *pgxpool.Pool, tx *pg.Transactor) *MemberRolesPG {
	if pool == nil || tx == nil {
		panic("adapters: NewMemberRolesPG pool and transactor required")
	}
	return &MemberRolesPG{tx: tx, q: db.New(pool)}
}

var _ query.MemberRolesReader = (*MemberRolesPG)(nil)

// ListMembersWithRoles satisfies [query.MemberRolesReader].
func (r *MemberRolesPG) ListMembersWithRoles(ctx context.Context, tenantID tenancy.ID, ids []memberid.ID, all bool) ([]query.MemberWithRoles, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("member roles: tenant id: %w", err)
	}
	asked := make([]pgtype.UUID, 0, len(ids))
	for _, id := range ids {
		u, perr := uuid.Parse(id.String())
		if perr != nil {
			return nil, fmt.Errorf("member roles: member id %q: %w", id, perr)
		}
		asked = append(asked, pgconv.PgUUID(u))
	}
	var out []query.MemberWithRoles
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		rows, qerr := membersForRanking(ctx, q, pgconv.PgUUID(tid), all, asked)
		if qerr != nil {
			return qerr
		}
		if len(rows) == 0 {
			return nil
		}
		found := make([]pgtype.UUID, len(rows))
		for i, row := range rows {
			found[i] = row.ID
		}
		roleRows, qerr := q.ListRolesOfMembers(ctx, db.ListRolesOfMembersParams{TenantID: pgconv.PgUUID(tid), MemberIds: found})
		if qerr != nil {
			return qerr
		}
		roles := make(map[uuid.UUID][]*role.Role, len(rows))
		for _, rr := range roleRows {
			mid := pgconv.UUIDFromPg(rr.MembershipID)
			roles[mid] = append(roles[mid], role.UnmarshalFromDB(role.Snapshot{
				ID: role.ID(pgconv.UUIDFromPg(rr.RoleID).String()), TenantID: tenantID, Name: rr.Name,
				IsSystemDefault: rr.IsSystemDefault, IsSuperAdmin: rr.IsSuperAdmin,
				HierarchyLevel: int(rr.HierarchyLevel), IsActive: rr.IsActive,
			}))
		}
		for _, row := range rows {
			m := query.MemberWithRoles{
				ID: memberid.ID(pgconv.UUIDFromPg(row.ID).String()), PersonID: person.ID(pgconv.UUIDFromPg(row.PersonID).String()),
				FirstName: row.FirstName, LastName: row.LastName, Status: row.Status,
				JoinedAt: row.JoinedAt.Time, LeftAt: row.LeftAt.Time,
				Roles: roles[pgconv.UUIDFromPg(row.ID)],
			}
			if row.JoinedOn.Valid {
				m.JoinedAt = row.JoinedOn.Time
			}
			if row.ReportsTo.Valid {
				m.ReportsTo = memberid.ID(pgconv.UUIDFromPg(row.ReportsTo).String())
			}
			out = append(out, m)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("member roles: %w", err)
	}
	return out, nil
}

// membersForRanking reads the whole company (all) or the asked members: two statements, so the asked
// ids are probed by key under any plan (lane ST).
func membersForRanking(ctx context.Context, q *db.Queries, tid pgtype.UUID, all bool, asked []pgtype.UUID) ([]db.ListMembersForRankingRow, error) {
	if !all {
		return q.ListMembersForRanking(ctx, db.ListMembersForRankingParams{TenantID: tid, Ids: asked})
	}
	rows, err := q.ListAllMembersForRanking(ctx, tid)
	if err != nil {
		return nil, err
	}
	out := make([]db.ListMembersForRankingRow, len(rows))
	for i, row := range rows {
		out[i] = db.ListMembersForRankingRow(row)
	}
	return out, nil
}
