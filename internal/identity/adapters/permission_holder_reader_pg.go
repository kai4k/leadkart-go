package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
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
// one of permissions, each with their rank, ordered by id. One read. "Effectively" is the token's
// rule (Membership.EffectivePermissions): a live role or an unexpired granted override, less a
// revoked override of the same permission; a super-admin role holds everything.
func (r *PermissionHolderReader) ActiveHoldersWithRank(ctx context.Context, tenantID tenant.ID, permissions []string) ([]RankedHolder, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("ranked holders: tenant id: %w", err)
	}
	now := pgconv.PgRequiredTimestamp(time.Now().UTC())
	var out []RankedHolder
	err = r.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListActiveHoldersWithRank(ctx, db.ListActiveHoldersWithRankParams{
			TenantID: pgconv.PgUUID(tid), Permissions: permissions, Now: now,
		})
		if qerr != nil {
			return qerr
		}
		for _, row := range rows {
			out = append(out, RankedHolder{ID: membership.ID(pgconv.UUIDFromPg(row.ID).String()), Rank: int(row.Rank)})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("ranked holders: %w", err)
	}
	return out, nil
}

// ActiveSuperUsers returns the active memberships of the tenant holding a live super-admin
// role (the token's is_super_user), ordered by id. One read.
func (r *PermissionHolderReader) ActiveSuperUsers(ctx context.Context, tenantID tenant.ID) ([]membership.ID, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("super users: tenant id: %w", err)
	}
	var out []membership.ID
	err = r.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListActiveSuperUsers(ctx, pgconv.PgUUID(tid))
		if qerr != nil {
			return qerr
		}
		for _, id := range rows {
			out = append(out, membership.ID(pgconv.UUIDFromPg(id).String()))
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
func (r *PermissionHolderReader) ActiveMembershipsHoldingAny(ctx context.Context, tenantID tenant.ID, permissions []string) ([]membership.ID, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("permission holders: tenant id: %w", err)
	}
	var out []membership.ID
	err = r.tx.WithinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListActiveMembershipsHoldingAnyPermission(ctx, db.ListActiveMembershipsHoldingAnyPermissionParams{
			TenantID: pgconv.PgUUID(tid), Permissions: permissions,
		})
		if qerr != nil {
			return qerr
		}
		for _, id := range rows {
			out = append(out, membership.ID(pgconv.UUIDFromPg(id).String()))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("permission holders: %w", err)
	}
	return out, nil
}
