package query_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
)

type fakeHolders []query.RankedHolder

func (f fakeHolders) ActiveHoldersWithRank(context.Context, tenant.ID, []string) ([]query.RankedHolder, error) {
	return f, nil
}

type fakeAncestors []string

func (f fakeAncestors) Ancestors(context.Context, tenancy.ID, string) ([]hierarchy.Node, error) {
	out := make([]hierarchy.Node, 0, len(f))
	for _, id := range f {
		out = append(out, hierarchy.Node{ID: id})
	}
	return out, nil
}

type defaultPolicy struct{}

func (defaultPolicy) ReadPolicy(context.Context, tenant.ID) (commercepolicy.Versioned, error) {
	return commercepolicy.Initial(), nil
}

func nearest(t *testing.T, holders fakeHolders, chain fakeAncestors, q query.NearestApproverQuery) string {
	t.Helper()
	got, err := query.NewNearestApproverHandler(holders, chain, defaultPolicy{}).Handle(t.Context(), q)
	require.NoError(t, err)
	return got
}

// The nearest ancestor who may decide is told; the Administrator tier is the fallback.
func TestNearestApprover_ChainBeforeAdmins(t *testing.T) {
	t.Parallel()
	holders := fakeHolders{{ID: "lead", Rank: 30}, {ID: "manager", Rank: 20}, {ID: "admin", Rank: 10}}
	q := query.NearestApproverQuery{TenantID: "t-1", Kind: approval.KindDiscount, Value: 1000, Requester: membership.ID("rep"), RequesterRank: 50}
	require.Equal(t, "manager", nearest(t, holders, fakeAncestors{"lead", "manager"}, q), "10% passes the lead's 8% to the manager")
	q.Value = 3000
	require.Equal(t, "admin", nearest(t, holders, fakeAncestors{"lead", "manager"}, q), "30% leaves the chain for the administrator")
	require.Empty(t, nearest(t, nil, nil, q), "nobody holds the permission")
}

// A holder who does not strictly outrank the requester is skipped, in the chain and in the tier.
func TestNearestApprover_SkipsHoldersAboveTheirRank(t *testing.T) {
	t.Parallel()
	holders := fakeHolders{{ID: "peer", Rank: 30}, {ID: "junior", Rank: 50}, {ID: "manager", Rank: 20}}
	q := query.NearestApproverQuery{TenantID: "t-1", Kind: approval.KindDiscount, Value: 800, Requester: membership.ID("lead"), RequesterRank: 30}
	require.Equal(t, "manager", nearest(t, holders, fakeAncestors{"peer", "junior", "manager"}, q))
}

// A kind that is neither a discount nor a write-off is refused, never routed as a discount.
func TestNearestApprover_RefusesAnUnknownKind(t *testing.T) {
	t.Parallel()
	q := query.NearestApproverQuery{TenantID: "t-1", Kind: approval.Kind("refund"), Value: 1, Requester: membership.ID("rep"), RequesterRank: 50}
	_, err := query.NewNearestApproverHandler(fakeHolders{}, fakeAncestors{}, defaultPolicy{}).Handle(t.Context(), q)
	require.ErrorIs(t, err, approval.ErrInvalid)
}
