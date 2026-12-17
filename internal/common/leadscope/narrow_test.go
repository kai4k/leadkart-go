package leadscope_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
)

// A list with no owner filter reads the scope's own filter, unchanged.
func TestNarrow_NoRequestIsTheScopesOwnFilter(t *testing.T) {
	t.Parallel()
	for name, s := range map[string]leadscope.Scope{
		"own":  leadscope.Resolve(leadscope.Input{MembershipID: me}, nil),
		"team": leadscope.Resolve(leadscope.Input{MembershipID: me, Team: true, Unassigned: true}, subtree([]string{me, report})),
		"all":  leadscope.All(),
		"zero": {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			members, pool, restricted := s.Narrow(nil, false)
			wantMembers, wantRestricted := s.LeadFilter()
			if !slices.Equal(members, wantMembers) || restricted != wantRestricted || pool {
				t.Fatalf("Narrow(nil, false) = %v, %v, %v; want the scope's LeadFilter %v, %v and no pool", members, pool, restricted, wantMembers, wantRestricted)
			}
		})
	}
}

// A caller who sees the whole company keeps every owner they name, and the filter still restricts.
func TestNarrow_AllScopeKeepsEveryRequested(t *testing.T) {
	t.Parallel()
	members, pool, restricted := leadscope.All().Narrow([]string{peer, strings.ToUpper(report)}, false)
	if !slices.Equal(members, []string{peer, report}) || pool || !restricted {
		t.Fatalf("all scope: %v, %v, %v; want [peer report] canonical, no pool, restricted", members, pool, restricted)
	}
}

// Review Focus 3: an owner outside the caller's scope is dropped; when nobody is left the read is
// still restricted, to nobody: an empty page, never the whole company.
func TestNarrow_OutsideScopeIsDroppedAndEmptyStaysRestricted(t *testing.T) {
	t.Parallel()
	s := leadscope.Resolve(leadscope.Input{MembershipID: me, Team: true}, subtree([]string{me, report}))
	members, pool, restricted := s.Narrow([]string{peer, report}, false)
	if !slices.Equal(members, []string{report}) || pool || !restricted {
		t.Fatalf("one in, one out: %v, %v, %v; want [report]", members, pool, restricted)
	}
	members, pool, restricted = s.Narrow([]string{peer}, false)
	if len(members) != 0 || pool || !restricted {
		t.Fatalf("nobody in scope: %v, %v, %v; want no members, no pool, restricted", members, pool, restricted)
	}
	// A blank or malformed id is nobody, never the unassigned pool.
	open := leadscope.Resolve(leadscope.Input{MembershipID: me, Unassigned: true}, nil)
	members, pool, restricted = open.Narrow([]string{"", "  ", "not-a-uuid"}, false)
	if len(members) != 0 || pool || !restricted {
		t.Fatalf("blank and malformed ids: %v, %v, %v; want nobody", members, pool, restricted)
	}
	// The zero scope sees nothing, whatever is asked.
	members, pool, restricted = leadscope.Scope{}.Narrow([]string{me}, true)
	if len(members) != 0 || pool || !restricted {
		t.Fatalf("zero scope: %v, %v, %v; want nothing", members, pool, restricted)
	}
}

// H4: a leaver stays in the tree, so a manager can still filter by them.
func TestNarrow_LeaverInTheTreeIsKept(t *testing.T) {
	t.Parallel()
	s := leadscope.Resolve(leadscope.Input{MembershipID: me, Team: true}, subtree([]string{me, report}, report))
	if members, _, restricted := s.Narrow([]string{report}, false); !slices.Equal(members, []string{report}) || !restricted {
		t.Fatalf("leaver: %v, %v; want [report]", members, restricted)
	}
}

// owner=none is the unassigned pool only for a caller who sees it; for anyone else it is an empty
// page, never the pool.
func TestNarrow_PoolOnlyForTheUnassignedReader(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		s        leadscope.Scope
		wantPool bool
	}{
		{"read_unassigned", leadscope.Resolve(leadscope.Input{MembershipID: me, Unassigned: true}, nil), true},
		{"all", leadscope.All(), true},
		{"own only", leadscope.Resolve(leadscope.Input{MembershipID: me}, nil), false},
		{"team without the pool", leadscope.Resolve(leadscope.Input{MembershipID: me, Team: true}, subtree([]string{me, report})), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			members, pool, restricted := tc.s.Narrow(nil, true)
			if len(members) != 0 || pool != tc.wantPool || !restricted {
				t.Fatalf("owner=none: %v, %v, %v; want no members, pool %v, restricted", members, pool, restricted, tc.wantPool)
			}
		})
	}
}

// The caller passes the owner values and the team member's subtree together: a union, each member
// once, in the order given.
func TestNarrow_OwnerAndTeamAreAUnion(t *testing.T) {
	t.Parallel()
	s := leadscope.Resolve(leadscope.Input{MembershipID: me, Team: true}, subtree([]string{me, report}))
	owners := []string{me}
	team := []string{report, me}
	members, pool, restricted := s.Narrow(append(owners, team...), false)
	if !slices.Equal(members, []string{me, report}) || pool || !restricted {
		t.Fatalf("union: %v, %v, %v; want [me report]", members, pool, restricted)
	}
}
