package adapters

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// PermissionHolderReader lists the active memberships of a company that hold a
// permission through a role (TxScopeTenant semantics: the GUC is bound from the
// explicit tenant id). Other modules reach it only through a port bound at
// the composition root.
type PermissionHolderReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewPermissionHolderReader constructs the reader.
func NewPermissionHolderReader(pool *pgxpool.Pool, tx *pg.Transactor) *PermissionHolderReader {
	return &PermissionHolderReader{tx: tx, q: db.New(pool)}
}

// RankedHolder is an active member who holds a permission, with their rank (authority.RankOf:
// Owner 0, Administrator 10, ..., 99 with no role).
type RankedHolder = query.RankedHolder

// ActiveHoldersWithRank returns the active memberships of the tenant that effectively hold at least
// one of permissions, each with their rank, ordered by id. The query names the candidates; who holds
// one is the token's rule (Membership.EffectivePermissions over the live roles; a super-admin role
// holds everything) and the rank is authority.RankOf.
func (r *PermissionHolderReader) ActiveHoldersWithRank(ctx context.Context, tenantID tenancy.ID, permissions []string) ([]RankedHolder, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("ranked holders: tenant id: %w", err)
	}
	now := time.Now().UTC()
	var out []RankedHolder
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		ids, qerr := q.ListActiveHolderCandidates(ctx, db.ListActiveHolderCandidatesParams{
			TenantID: pgconv.PgUUID(tid), Permissions: permissions, Now: pgconv.PgRequiredTimestamp(now),
		})
		if qerr != nil || len(ids) == 0 {
			return qerr
		}
		rows, qerr := q.ListMembershipsByIDs(ctx, ids)
		if qerr != nil {
			return qerr
		}
		members, qerr := hydrateMemberships(ctx, q, rows)
		if qerr != nil {
			return qerr
		}
		roles, qerr := rolesOf(ctx, q, members)
		if qerr != nil {
			return qerr
		}
		for _, m := range members {
			var live []*role.Role
			for _, id := range m.RoleAssignments() {
				if rl := roles[id]; rl != nil && rl.IsActive() {
					live = append(live, rl)
				}
			}
			if holdsAny(m, live, permissions, now) {
				out = append(out, RankedHolder{ID: m.ID(), Rank: int(authority.RankOf(live))})
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("ranked holders: %w", err)
	}
	slices.SortFunc(out, func(a, b RankedHolder) int { return strings.Compare(a.ID.String(), b.ID.String()) })
	return out, nil
}

// rolesOf reads every role assigned to any of members, by id.
func rolesOf(ctx context.Context, q *db.Queries, members []*membership.Membership) (map[role.ID]*role.Role, error) {
	seen := map[role.ID]bool{}
	var ids []pgtype.UUID
	for _, m := range members {
		for _, id := range m.RoleAssignments() {
			if seen[id] {
				continue
			}
			seen[id] = true
			u, err := uuid.Parse(id.String())
			if err != nil {
				return nil, fmt.Errorf("role id %q: %w", id, err)
			}
			ids = append(ids, pgconv.PgUUID(u))
		}
	}
	rows, err := q.GetRolesByIDsIncludingInactive(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[role.ID]*role.Role, len(rows))
	for _, row := range rows {
		got, err := rowToRole(row)
		if err != nil {
			return nil, err
		}
		out[got.ID()] = got
	}
	return out, nil
}

// holdsAny reports whether the member, with these live roles, effectively holds one of permissions.
func holdsAny(m *membership.Membership, live []*role.Role, permissions []string, now time.Time) bool {
	return slices.ContainsFunc(live, (*role.Role).IsSuperAdmin) ||
		slices.ContainsFunc(m.EffectivePermissions(live, now), func(p *permission.Permission) bool {
			return slices.Contains(permissions, p.Name())
		})
}

// ActiveSuperUsers returns the active memberships of the tenant holding a live super-admin
// role (the token's is_super_user), ordered by id. One read.
func (r *PermissionHolderReader) ActiveSuperUsers(ctx context.Context, tenantID tenancy.ID) ([]memberid.ID, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("super users: tenant id: %w", err)
	}
	var out []memberid.ID
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListActiveSuperUsers(ctx, pgconv.PgUUID(tid))
		if qerr != nil {
			return qerr
		}
		for _, id := range rows {
			out = append(out, memberid.ID(pgconv.UUIDFromPg(id).String()))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("super users: %w", err)
	}
	return out, nil
}

// ActiveMembershipsHoldingAny returns the active memberships of the tenant whose
// roles grant at least one of permissions (or are super-admin roles).
func (r *PermissionHolderReader) ActiveMembershipsHoldingAny(ctx context.Context, tenantID tenancy.ID, permissions []string) ([]memberid.ID, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("permission holders: tenant id: %w", err)
	}
	var out []memberid.ID
	err = r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListActiveMembershipsHoldingAnyPermission(ctx, db.ListActiveMembershipsHoldingAnyPermissionParams{
			TenantID: pgconv.PgUUID(tid), Permissions: permissions,
		})
		if qerr != nil {
			return qerr
		}
		for _, id := range rows {
			out = append(out, memberid.ID(pgconv.UUIDFromPg(id).String()))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("permission holders: %w", err)
	}
	return out, nil
}
