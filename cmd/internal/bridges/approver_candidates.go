package bridges

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// ApproverHolders binds Orders' HolderReader (the active holders of the approving permission, with
// their rank) to Identity's RankedHoldersHandler. Identity decides who holds and at what rank.
type ApproverHolders struct {
	Query identityquery.RankedHoldersHandler
}

var _ ordersquery.HolderReader = ApproverHolders{}

// ActiveHoldersWithRank satisfies [ordersquery.HolderReader].
func (b ApproverHolders) ActiveHoldersWithRank(ctx context.Context, tenantID tenant.ID, permissions []string) ([]ordersquery.RankedHolder, error) {
	got, err := b.Query.Handle(ctx, identityquery.RankedHoldersQuery{TenantID: tenantID, Permissions: permissions})
	if err != nil {
		return nil, err
	}
	out := make([]ordersquery.RankedHolder, len(got))
	for i, h := range got {
		out[i] = ordersquery.RankedHolder{ID: h.ID, Rank: h.Rank}
	}
	return out, nil
}

// ApproverAncestors binds Orders' AncestorReader (the managers above a requester) to Identity's
// AncestorsHandler: Identity owns the reporting tree.
type ApproverAncestors struct {
	Query identityquery.AncestorsHandler
}

var _ ordersquery.AncestorReader = ApproverAncestors{}

// Ancestors satisfies [ordersquery.AncestorReader].
func (b ApproverAncestors) Ancestors(ctx context.Context, tenantID tenancy.ID, memberID string) ([]hierarchy.Node, error) {
	return b.Query.Handle(ctx, identityquery.AncestorsQuery{TenantID: tenant.ID(tenantID), MemberID: membership.ID(memberID)})
}
