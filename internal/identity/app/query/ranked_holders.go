package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// RankedHolder is an Active member who holds a permission, with their rank (authority.RankOf: Owner
// 0, Administrator 10, ..., 99 with no role).
type RankedHolder struct {
	ID   membership.ID
	Rank int
}

// RankedHolderReader is the read model of who holds any of a set of permissions, with their rank.
type RankedHolderReader interface {
	ActiveHoldersWithRank(ctx context.Context, tenantID tenant.ID, permissions []string) ([]RankedHolder, error)
}

// RankedHoldersQuery asks for the Active holders of any of Permissions.
type RankedHoldersQuery struct {
	TenantID    tenant.ID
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
