package permission

import (
	"slices"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Names flattens permissions to wire-stable name strings for the JWT `permission` claim. Order is
// stabilised by sorting so two logins with the same effective set produce byte-identical claim
// arrays (cache-friendly and diff-friendly in audit logs). Nil entries are skipped.
func Names(perms []*Permission) []string {
	if len(perms) == 0 {
		return nil
	}
	out := make([]string, 0, len(perms))
	for _, p := range perms {
		if p == nil {
			continue
		}
		out = append(out, p.Name())
	}
	slices.Sort(out)
	return out
}

// ClaimNames is [Names] for a token minted for a member of the tenant with slug: the three
// role-management names are LeadKart platform authority (ADR 0073 addendum), so a company member's
// claim (and /me.permissions) never lists them, whatever a role or an override carries. The
// platform tenant's own members keep what they hold.
func ClaimNames(perms []*Permission, slug string) []string {
	if slug == tenant.PlatformSlug {
		return Names(perms)
	}
	kept := make([]*Permission, 0, len(perms))
	for _, p := range perms {
		if p != nil && !IsPlatformManagedRole(p.Name()) {
			kept = append(kept, p)
		}
	}
	return Names(kept)
}
