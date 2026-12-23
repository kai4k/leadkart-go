package permission_test

import (
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

func TestClaimNames_ScopedToSlug(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	perms := []*permission.Permission{
		permission.FromConstant(p.Roles.Update),
		permission.FromConstant(p.Roles.Assign),
		nil,
		permission.FromConstant(p.Roles.Create),
	}
	if got, want := permission.ClaimNames(perms, "acme"), []string{p.Roles.Assign}; !slices.Equal(got, want) {
		t.Errorf("company member: %v, want %v", got, want)
	}
	if got, want := permission.ClaimNames(perms, tenancy.PlatformSlug), []string{p.Roles.Assign, p.Roles.Create, p.Roles.Update}; !slices.Equal(got, want) {
		t.Errorf("platform member: %v, want %v (sorted, nothing dropped)", got, want)
	}
	if got := permission.Names(nil); got != nil {
		t.Errorf("Names(nil) = %v, want nil", got)
	}
}
