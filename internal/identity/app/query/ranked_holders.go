package query

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// RankedHolder is an Active member who holds a permission, with their rank (authority.RankOf: Owner
// 0, Administrator 10, ..., 99 with no role).
type RankedHolder struct {
	ID   memberid.ID
	Rank int
}

// HolderCandidate is an Active member who may hold a permission: every role assigned to them (live
// or not) and their own overrides.
type HolderCandidate struct {
	ID      memberid.ID
	Roles   []*role.Role
	Granted []membership.GrantedOverride
	Revoked []*permission.Permission
}

// RankHolders keeps the candidates who hold any of permissions by the token's rule (a super-admin
// role holds everything; otherwise [membership.Membership.EffectivePermissions] over the live roles)
// and ranks them by [authority.RankOf], in the given order.
func RankHolders(candidates []HolderCandidate, permissions []string, now time.Time) []RankedHolder {
	var out []RankedHolder
	for _, c := range candidates {
		live := slices.DeleteFunc(slices.Clone(c.Roles), func(r *role.Role) bool { return !r.IsActive() })
		m := membership.UnmarshalFromDB(membership.Snapshot{GrantedPermissions: c.Granted, RevokedPermissions: c.Revoked})
		if !slices.ContainsFunc(live, (*role.Role).IsSuperAdmin) &&
			!slices.ContainsFunc(m.EffectivePermissions(live, now), func(p *permission.Permission) bool {
				return slices.Contains(permissions, p.Name())
			}) {
			continue
		}
		out = append(out, RankedHolder{ID: c.ID, Rank: int(authority.RankOf(live))})
	}
	return out
}

// RankedHolderReader is the read model of who holds any of a set of permissions, with their rank.
type RankedHolderReader interface {
	ActiveHoldersWithRank(ctx context.Context, tenantID tenancy.ID, permissions []string) ([]RankedHolder, error)
}

// RankedHoldersQuery asks for the Active holders of any of Permissions.
type RankedHoldersQuery struct {
	TenantID    tenancy.ID
	Permissions []string
}

// RankedHoldersHandler serves Orders (the nearest approver) and the email-change approvers the
// Active members who effectively hold a permission, with their rank. "Effectively" is the token's
// rule: a live role or an unexpired granted override, less a revoked one; a super-admin role holds
// everything.
type RankedHoldersHandler struct{ holders RankedHolderReader }

// NewRankedHoldersHandler wires the handler.
func NewRankedHoldersHandler(r RankedHolderReader) RankedHoldersHandler {
	if r == nil {
		panic("query: NewRankedHoldersHandler holders required")
	}
	return RankedHoldersHandler{holders: r}
}

// Handle answers the holders, ordered by id.
func (h RankedHoldersHandler) Handle(ctx context.Context, q RankedHoldersQuery) ([]RankedHolder, error) {
	if q.TenantID.IsZero() || len(q.Permissions) == 0 {
		return nil, errors.New("ranked_holders: tenant id and permissions required")
	}
	out, err := h.holders.ActiveHoldersWithRank(ctx, q.TenantID, q.Permissions)
	if err != nil {
		return nil, fmt.Errorf("ranked_holders: %w", err)
	}
	return out, nil
}
