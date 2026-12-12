package ports

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/home/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

func TestCallerOf_ReadsTheTokenTheQueuesPreCheck(t *testing.T) {
	t.Parallel()
	orders := permission.IdentityPermissions.Orders
	tid := uuid.NewString()
	rank := 3
	at := func(c *jwt.Claims) *jwt.Claims { c.TenantID = tid; c.MembershipID = uuid.NewString(); return c }

	t.Run("no token decides nothing", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, query.Caller{}, callerOf(t.Context()))
	})
	t.Run("a discount-only approver", func(t *testing.T) {
		t.Parallel()
		c := at(&jwt.Claims{Rank: &rank, Permissions: []string{orders.Discounts.Approve}})
		ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tid))
		got := callerOf(ctx)
		require.Equal(t, c.MembershipID, got.MembershipID)
		require.Equal(t, &rank, got.Rank)
		require.True(t, got.MayApproveDiscount)
		require.False(t, got.MayApproveWriteOff)
		require.False(t, got.Impersonating)
		require.True(t, got.DecidesOrders())
	})
	t.Run("a write-off-only approver", func(t *testing.T) {
		t.Parallel()
		c := at(&jwt.Claims{Rank: &rank, Permissions: []string{orders.WriteOffs.Approve}})
		got := callerOf(tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tid)))
		require.True(t, got.MayApproveWriteOff)
		require.False(t, got.MayApproveDiscount)
		require.True(t, got.DecidesOrders())
	})
	t.Run("the Administrator tier decides permission requests and email changes", func(t *testing.T) {
		t.Parallel()
		admin := 0
		idp := permission.IdentityPermissions
		c := at(&jwt.Claims{Rank: &admin, Permissions: []string{idp.Roles.Approve, idp.Users.Update}})
		got := callerOf(tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tid)))
		require.True(t, got.DecidesPermissions)
		require.True(t, got.DecidesEmailChanges)
	})
	t.Run("below the Administrator tier, email changes are not decided", func(t *testing.T) {
		t.Parallel()
		for _, below := range []int{11, int(authority.RankManager)} {
			c := at(&jwt.Claims{Rank: &below, Permissions: []string{permission.IdentityPermissions.Users.Update}})
			got := callerOf(tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tid)))
			require.False(t, got.DecidesEmailChanges, "rank %d", below)
		}
	})
	t.Run("a member with no approving permission", func(t *testing.T) {
		t.Parallel()
		c := at(&jwt.Claims{Rank: &rank})
		got := callerOf(tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tid)))
		require.False(t, got.MayApproveDiscount || got.MayApproveWriteOff)
		require.False(t, got.DecidesOrders())
	})
	t.Run("an impersonation session decides no order request", func(t *testing.T) {
		t.Parallel()
		c := at(&jwt.Claims{Rank: &rank, Permissions: []string{orders.Discounts.Approve}, Act: &jwt.ActClaim{Sub: uuid.NewString()}})
		got := callerOf(tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tid)))
		require.True(t, got.Impersonating)
		require.False(t, got.DecidesOrders())
	})
}
