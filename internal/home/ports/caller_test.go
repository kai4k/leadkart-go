package ports

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/home/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
)

func TestCallerOf_ReadsTheTokenTheQueuesPreCheck(t *testing.T) {
	t.Parallel()
	// The host binds the real policy (Identity's authority); here a stand-in that decides both.
	authority := CallerAuthority(func(context.Context) (bool, bool) { return true, true })
	orders := permission.IdentityPermissions.Orders
	tid := uuid.NewString()
	rank := 3
	at := func(c *jwt.Claims) *jwt.Claims { c.TenantID = tid; c.MembershipID = uuid.NewString(); return c }

	t.Run("no token decides nothing", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, query.Caller{}, callerOf(t.Context(), authority))
	})
	t.Run("a discount-only approver", func(t *testing.T) {
		t.Parallel()
		c := at(&jwt.Claims{Rank: &rank, Permissions: []string{orders.Discounts.Approve}})
		ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tid))
		got := callerOf(ctx, authority)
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
		got := callerOf(tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tid)), authority)
		require.True(t, got.MayApproveWriteOff)
		require.False(t, got.MayApproveDiscount)
		require.True(t, got.DecidesOrders())
	})
	t.Run("what the host-bound authority decides is carried", func(t *testing.T) {
		t.Parallel()
		admin := 0
		idp := permission.IdentityPermissions
		c := at(&jwt.Claims{Rank: &admin, Permissions: []string{idp.Roles.Approve, idp.Users.Update}})
		got := callerOf(tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tid)), authority)
		require.True(t, got.DecidesPermissions)
		require.True(t, got.DecidesEmailChanges)
	})
	t.Run("a member with no approving permission", func(t *testing.T) {
		t.Parallel()
		c := at(&jwt.Claims{Rank: &rank})
		got := callerOf(tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tid)), authority)
		require.False(t, got.MayApproveDiscount || got.MayApproveWriteOff)
		require.False(t, got.DecidesOrders())
	})
	t.Run("an impersonation session decides no order request", func(t *testing.T) {
		t.Parallel()
		c := at(&jwt.Claims{Rank: &rank, Permissions: []string{orders.Discounts.Approve}, Act: &jwt.ActClaim{Sub: uuid.NewString()}})
		got := callerOf(tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tid)), authority)
		require.True(t, got.Impersonating)
		require.False(t, got.DecidesOrders())
	})
}
