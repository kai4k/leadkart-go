package leadscope_test

import (
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
)

const (
	me     = "0190a000-0000-7000-8000-00000000000a"
	report = "0190a000-0000-7000-8000-00000000000b"
	peer   = "0190a000-0000-7000-8000-00000000000c"
)

// subtree is the reporting tree under a member as a consumer's TeamReader reads it: ids (the root
// included), left lists the members who have left (they stay in the tree, ADR 0076 H4).
func subtree(ids []string, left ...string) []hierarchy.Node {
	out := make([]hierarchy.Node, 0, len(ids))
	for i, m := range ids {
		out = append(out, hierarchy.Node{ID: m, Left: slices.Contains(left, m), Depth: min(i, 1)})
	}
	return out
}

func TestResolve(t *testing.T) {
	t.Parallel()
	mine := subtree([]string{me, report})
	tests := []struct {
		name        string
		in          leadscope.Input
		wantAll     bool
		wantMembers []string
		wantAllows  map[string]bool
	}{
		{"all wins over team", leadscope.Input{MembershipID: me, All: true, Team: true}, true, nil, map[string]bool{me: true, peer: true, "": true}},
		{"team is me and everyone under me", leadscope.Input{MembershipID: me, Team: true}, false, []string{me, report}, map[string]bool{me: true, report: true, peer: false}},
		{"neither is only me", leadscope.Input{MembershipID: me}, false, []string{me}, map[string]bool{me: true, report: false, peer: false}},
		{"membership id spelt in capitals is the same member", leadscope.Input{MembershipID: "0190A000-0000-7000-8000-00000000000A"}, false, []string{me}, map[string]bool{me: true}},
		{"no usable membership sees nothing", leadscope.Input{MembershipID: "not-a-uuid"}, false, nil, map[string]bool{me: false, "": false}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := leadscope.Resolve(tt.in, mine)
			if s.Unrestricted() != tt.wantAll {
				t.Errorf("Unrestricted = %v, want %v", s.Unrestricted(), tt.wantAll)
			}
			if got := slices.Sorted(slices.Values(s.Members())); !slices.Equal(got, slices.Sorted(slices.Values(tt.wantMembers))) {
				t.Errorf("Members = %v, want %v", got, tt.wantMembers)
			}
			for who, want := range tt.wantAllows {
				if got := s.Allows(who); got != want {
					t.Errorf("Allows(%q) = %v, want %v", who, got, want)
				}
			}
		})
	}
}

// The caller reads a subtree only when the input asks for the team tier and nothing wider: TeamRoot
// names whose subtree, in canonical form, or "" for no read at all.
func TestInput_TeamRoot(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		in   leadscope.Input
		want string
	}{
		"team":                    {leadscope.Input{MembershipID: me, Team: true}, me},
		"team, id in capitals":    {leadscope.Input{MembershipID: "0190A000-0000-7000-8000-00000000000A", Team: true}, me},
		"all needs no tree":       {leadscope.Input{MembershipID: me, All: true, Team: true}, ""},
		"own needs no tree":       {leadscope.Input{MembershipID: me}, ""},
		"no usable identity":      {leadscope.Input{MembershipID: "not-a-uuid", Team: true}, ""},
		"unassigned alone, no id": {leadscope.Input{Unassigned: true}, ""},
	} {
		if got := tc.in.TeamRoot(); got != tc.want {
			t.Errorf("%s: TeamRoot = %q, want %q", name, got, tc.want)
		}
	}
}

// ADR 0076 H4: the team of a member includes the members who have left, so their records stay
// visible up the chain; but a member who has left is never an assignment target (W5).
func TestResolve_TeamIncludesLeftMembersButTheyAreNotAssignable(t *testing.T) {
	t.Parallel()
	s := leadscope.Resolve(leadscope.Input{MembershipID: me, Team: true}, subtree([]string{me, report, peer}, report))
	if !s.Allows(report) {
		t.Error("a leaver's records must stay visible to the chain above them")
	}
	for who, want := range map[string]bool{me: true, peer: true, report: false, "0190a000-0000-7000-8000-0000000000dd": false, "": false} {
		if got := s.MayAssignTo(who); got != want {
			t.Errorf("MayAssignTo(%q) = %v, want %v", who, got, want)
		}
	}
}

// ADR 0079: an inactive member (switched off, still with the company) is a node that has not
// left, so a manager may assign to them; only a member who has left is refused.
func TestTeamScope_MayAssignToInactiveNotLeft(t *testing.T) {
	t.Parallel()
	inactiveReport, leftReport := report, peer
	s := leadscope.Resolve(leadscope.Input{MembershipID: me, Team: true}, subtree([]string{me, inactiveReport, leftReport}, leftReport))
	if !s.MayAssignTo(inactiveReport) {
		t.Error("an inactive member must stay assignable")
	}
	if s.MayAssignTo(leftReport) {
		t.Error("a member who has left must not be assignable")
	}
}

// ADR 0076 W5: an all-scope actor may assign to anyone; the caller confirms the target is an
// active member of the company, because the scope does not enumerate the company.
func TestMayAssignTo_UnrestrictedScopeAnswersTrue(t *testing.T) {
	t.Parallel()
	if !leadscope.All().MayAssignTo(peer) {
		t.Error("an unrestricted scope may assign to any member (the caller checks they are active)")
	}
	var zero leadscope.Scope
	if zero.MayAssignTo(me) {
		t.Error("the zero scope assigns to nobody")
	}
}

// ADR 0076 V5: the unassigned pool is its own permission; all includes it, nothing else does.
func TestResolve_UnassignedPool(t *testing.T) {
	t.Parallel()
	mine := subtree([]string{me, report})
	for name, tc := range map[string]struct {
		in   leadscope.Input
		want bool
	}{
		"none":                    {leadscope.Input{MembershipID: me}, false},
		"team alone":              {leadscope.Input{MembershipID: me, Team: true}, false},
		"the unassigned perm":     {leadscope.Input{MembershipID: me, Team: true, Unassigned: true}, true},
		"all implies the pool":    {leadscope.Input{MembershipID: me, All: true}, true},
		"unassigned with no self": {leadscope.Input{MembershipID: "not-a-uuid", Unassigned: true}, true},
	} {
		s := leadscope.Resolve(tc.in, mine)
		if got := s.SeesUnassigned(); got != tc.want {
			t.Errorf("%s: SeesUnassigned = %v, want %v", name, got, tc.want)
		}
		if got := s.Allows(""); got != tc.want {
			t.Errorf("%s: Allows(unassigned lead) = %v, want %v", name, got, tc.want)
		}
	}
	var zero leadscope.Scope
	if zero.SeesUnassigned() {
		t.Error("the zero scope sees no unassigned lead")
	}
}

func TestResolve_TeamAlwaysIncludesSelfAndIgnoresATreeItDidNotAskFor(t *testing.T) {
	t.Parallel()
	// the hierarchy answers nothing for me (not in the tree): I still see my own
	if s := leadscope.Resolve(leadscope.Input{MembershipID: me, Team: true}, nil); !s.Allows(me) {
		t.Fatal("Allows(me) = false, want my own always in")
	}
	// a tree handed to an input with no team tier widens nothing
	if s := leadscope.Resolve(leadscope.Input{MembershipID: me}, subtree([]string{me, report})); s.Allows(report) {
		t.Fatal("own scope must not take in a subtree it did not ask for")
	}
	// nodes with unusable ids are skipped, duplicates collapse
	s := leadscope.Resolve(leadscope.Input{MembershipID: me, Team: true}, subtree([]string{me, "junk", report, report}))
	if got := s.MemberCount(); got != 2 {
		t.Fatalf("MemberCount = %d, want 2 (me, report)", got)
	}
}

func TestZeroScopeSeesNothing(t *testing.T) {
	t.Parallel()
	var s leadscope.Scope
	if s.Unrestricted() || s.Allows(me) {
		t.Fatal("the zero Scope must deny: forgetting to resolve a scope can never leak")
	}
}

func TestLeadFilter(t *testing.T) {
	t.Parallel()
	mine := subtree([]string{me, report})

	if members, restricted := leadscope.Resolve(leadscope.Input{MembershipID: me, All: true}, mine).LeadFilter(); restricted || members != nil {
		t.Fatalf("all: members=%v restricted=%v, want no restriction", members, restricted)
	}
	members, restricted := leadscope.Resolve(leadscope.Input{MembershipID: me, Team: true}, mine).LeadFilter()
	if !restricted || !slices.Equal(slices.Sorted(slices.Values(members)), []string{me, report}) {
		t.Fatalf("team: members=%v restricted=%v, want me and report, restricted", members, restricted)
	}
	members, restricted = leadscope.Resolve(leadscope.Input{MembershipID: peer}, mine).LeadFilter()
	if !restricted || !slices.Equal(members, []string{peer}) {
		t.Fatalf("own: members=%v restricted=%v, want peer, restricted", members, restricted)
	}
	// a scope with nobody in it is restricted to NOTHING, not unrestricted
	var none leadscope.Scope
	if members, restricted = none.LeadFilter(); !restricted || len(members) != 0 {
		t.Fatalf("zero scope: members=%v restricted=%v, want restricted to nothing", members, restricted)
	}
}

// LeadVerdict answers a single-lead check without reading the lead where the scope alone decides:
// the whole company sees every lead, a scope with nobody and no unassigned pool sees none.
func TestLeadVerdict(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		s              leadscope.Scope
		visible, known bool
	}{
		"all":                  {leadscope.All(), true, true},
		"zero":                 {leadscope.Scope{}, false, true},
		"own needs the lead":   {leadscope.Resolve(leadscope.Input{MembershipID: me}, nil), false, false},
		"pool alone needs it":  {leadscope.Resolve(leadscope.Input{Unassigned: true}, nil), false, false},
		"no identity, no pool": {leadscope.Resolve(leadscope.Input{MembershipID: "x"}, nil), false, true},
	} {
		if v, k := tc.s.LeadVerdict(); v != tc.visible || k != tc.known {
			t.Errorf("%s: LeadVerdict = %v, %v, want %v, %v", name, v, k, tc.visible, tc.known)
		}
	}
}

// Review G4 scope M-5 and M-1: a lead that does not exist is not "unassigned". A scope that sees the
// unassigned pool still does not see an unknown lead, and the whole-company scope sees a found lead.
func TestSeesLead_UnknownLeadIsNotUnassigned(t *testing.T) {
	t.Parallel()
	pool := leadscope.Resolve(leadscope.Input{MembershipID: me, Team: true, Unassigned: true}, subtree([]string{me}))
	if pool.SeesLead("", false) {
		t.Error("an unknown lead is not visible through the unassigned pool")
	}
	if !pool.SeesLead("", true) {
		t.Error("the unassigned pool sees a real unassigned lead")
	}
	if leadscope.All().SeesLead("", false) {
		t.Error("an unknown lead is not visible even to the whole company")
	}
	for assignee, want := range map[string]bool{me: true, report: true, peer: false, "": false} {
		team := leadscope.Resolve(leadscope.Input{MembershipID: me, Team: true}, subtree([]string{me, report}))
		if got := team.SeesLead(assignee, true); got != want {
			t.Errorf("team.SeesLead(%q) = %v, want %v", assignee, got, want)
		}
	}
}

// MemberCount answers the number of assignees in scope without the defensive copy Members makes.
func TestMemberCount(t *testing.T) {
	t.Parallel()
	scope := leadscope.Resolve(leadscope.Input{MembershipID: me, Team: true}, subtree([]string{me, report}))
	if got, want := scope.MemberCount(), len(scope.Members()); got != want || got != 2 {
		t.Errorf("MemberCount = %d, Members = %d, want 2", got, want)
	}
	if got := leadscope.All().MemberCount(); got != 0 {
		t.Errorf("the whole-company scope lists no members, MemberCount = %d", got)
	}
}
