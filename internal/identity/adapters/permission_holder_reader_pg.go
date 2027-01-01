package adapters

import (
	"context"
	"fmt"
	"time"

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
// one of permissions, each with their rank, ordered by id. Who holds and at what rank is
// [query.RankHolders]; this reads the candidates, their roles and their overrides.
func (r *PermissionHolderReader) ActiveHoldersWithRank(ctx context.Context, tenantID tenancy.ID, permissions []string) ([]RankedHolder, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("ranked holders: tenant id: %w", err)
	}
	var out []RankedHolder
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		candidates, cerr := holderCandidates(ctx, r.q.WithTx(tx), pgconv.PgUUID(tid), permissions)
		if cerr != nil {
			return cerr
		}
		out = query.RankHolders(candidates, permissions, time.Now().UTC())
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("ranked holders: %w", err)
	}
	return out, nil
}

// holderCandidates is four batch reads: the candidates, their assignments, those roles, their overrides.
func holderCandidates(ctx context.Context, q *db.Queries, tid pgtype.UUID, permissions []string) ([]query.HolderCandidate, error) {
	ids, err := q.ListActiveHolderCandidates(ctx, db.ListActiveHolderCandidatesParams{TenantID: tid, Permissions: permissions})
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	assigned, err := q.ListRolesOfMembers(ctx, db.ListRolesOfMembersParams{TenantID: tid, MemberIds: ids})
	if err != nil {
		return nil, err
	}
	roleIDs := make([]pgtype.UUID, len(assigned))
	for i, a := range assigned {
		roleIDs[i] = a.RoleID
	}
	roleRows, err := q.GetRolesByIDsIncludingInactive(ctx, roleIDs)
	if err != nil {
		return nil, err
	}
	byID := make(map[uuid.UUID]*role.Role, len(roleRows))
	for _, row := range roleRows {
		got, err := rowToRole(row)
		if err != nil {
			return nil, err
		}
		byID[pgconv.UUIDFromPg(row.ID)] = got
	}
	roles := make(map[uuid.UUID][]*role.Role, len(ids))
	for _, a := range assigned {
		if got := byID[pgconv.UUIDFromPg(a.RoleID)]; got != nil {
			mid := pgconv.UUIDFromPg(a.MembershipID)
			roles[mid] = append(roles[mid], got)
		}
	}
	overrideRows, err := q.ListPermissionOverridesByMemberships(ctx, ids)
	if err != nil {
		return nil, err
	}
	overrides := make(map[uuid.UUID][]db.IdentityMembershipPermissionOverride, len(ids))
	for _, o := range overrideRows {
		mid := pgconv.UUIDFromPg(o.MembershipID)
		overrides[mid] = append(overrides[mid], o)
	}
	out := make([]query.HolderCandidate, len(ids))
	for i, id := range ids {
		mid := pgconv.UUIDFromPg(id)
		granted, revoked, err := splitPermissionOverrides(overrides[mid])
		if err != nil {
			return nil, err
		}
		out[i] = query.HolderCandidate{ID: memberid.ID(mid.String()), Roles: roles[mid], Granted: granted, Revoked: revoked}
	}
	return out, nil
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
