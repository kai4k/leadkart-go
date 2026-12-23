package host

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
)

func TestHomeCallerAuthority_FollowsIdentitysPolicy(t *testing.T) {
	t.Parallel()
	idp := permission.IdentityPermissions
	tid := uuid.NewString()
	ctxAt := func(rank int, perms ...string) *jwt.Claims {
		return &jwt.Claims{TenantID: tid, MembershipID: uuid.NewString(), Rank: &rank, Permissions: perms}
	}
	t.Run("the Administrator tier decides permission requests and email changes", func(t *testing.T) {
		t.Parallel()
		c := ctxAt(0, idp.Roles.Approve, idp.Users.Update)
		perms, emails := homeCallerAuthority(tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tid)))
		require.True(t, perms)
		require.True(t, emails)
	})
	t.Run("below the Administrator tier, email changes are not decided", func(t *testing.T) {
		t.Parallel()
		for _, below := range []int{11, int(authority.RankManager)} {
			c := ctxAt(below, idp.Users.Update)
			_, emails := homeCallerAuthority(tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tid)))
			require.False(t, emails, "rank %d", below)
		}
	})
	t.Run("no token decides nothing", func(t *testing.T) {
		t.Parallel()
		perms, emails := homeCallerAuthority(t.Context())
		require.False(t, perms || emails)
	})
}
