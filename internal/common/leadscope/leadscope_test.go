package leadscope_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

const (
	me     = "0190a000-0000-7000-8000-00000000000a"
	report = "0190a000-0000-7000-8000-00000000000b"
	peer   = "0190a000-0000-7000-8000-00000000000c"
	tid    = tenancy.ID("0190a000-0000-7000-8000-0000000000ff")
)

// fakeTeam answers the reporting tree: under[m] is m's subtree (m included), left lists the
// members who have left (they stay in the tree, ADR 0076 H4).
type fakeTeam struct {
	under map[string][]string
	left  []string
	err   error
	calls int
}

func (f *fakeTeam) Subtree(_ context.Context, _ tenancy.ID, id string) ([]hierarchy.Node, error) {
	f.calls++
	out := make([]hierarchy.Node, 0, len(f.under[id]))
	for i, m := range f.under[id] {
		out = append(out, hierarchy.Node{ID: m, Left: slices.Contains(f.left, m), Depth: min(i, 1)})
	}
	return out, f.err
}

// fakeLeads is a LeadSource over a lead -> assignee map.
type fakeLeads struct {
	assignee map[string]string
	err      error
}

func (f fakeLeads) LeadIDsAssignedTo(_ context.Context, _ tenancy.ID, members []string) ([]string, error) {
	var out []string
	for lead, a := range f.assignee {
		if slices.Contains(members, a) {
			out = append(out, lead)
		}
	}
	slices.Sort(out)
	return out, f.err
}

func (f fakeLeads) AssigneeOf(_ context.Context, _ tenancy.ID, lead string) (string, bool, error) {
	a, found := f.assignee[lead]
	return a, found, f.err
}

func TestResolve(t *testing.T) {
	t.Parallel()
	team := &fakeTeam{under: map[string][]string{me: {me, report}}}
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
			s, err := leadscope.Resolve(t.Context(), team, tid, tt.in)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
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

// ADR 0076 H4: the team of a member includes the members who have left, so their records stay
// visible up the chain; but a member who has left is never an assignment target (W5).
func TestResolve_TeamIncludesLeftMembersButTheyAreNotAssignable(t *testing.T) {
	t.Parallel()
	team := &fakeTeam{under: map[string][]string{me: {me, report, peer}}, left: []string{report}}
	s, err := leadscope.Resolve(t.Context(), team, tid, leadscope.Input{MembershipID: me, Team: true})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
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
	team := &fakeTeam{under: map[string][]string{me: {me, inactiveReport, leftReport}}, left: []string{leftReport}}
	s, err := leadscope.Resolve(t.Context(), team, tid, leadscope.Input{MembershipID: me, Team: true})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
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
	team := &fakeTeam{under: map[string][]string{me: {me, report}}}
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
		s, err := leadscope.Resolve(t.Context(), team, tid, tc.in)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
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

func TestResolve_TeamAlwaysIncludesSelfAndNeedsNoReaderWithoutTeam(t *testing.T) {
	t.Parallel()
	// the hierarchy answers nothing for me (not in the tree): I still see my own
	s, err := leadscope.Resolve(t.Context(), &fakeTeam{}, tid, leadscope.Input{MembershipID: me, Team: true})
	if err != nil || !s.Allows(me) {
		t.Fatalf("Resolve: %v, Allows(me) = %v, want my own always in", err, s.Allows(me))
	}
	// a module with no team tier passes a nil reader and never reaches for it
	if _, err := leadscope.Resolve(t.Context(), nil, tid, leadscope.Input{MembershipID: me}); err != nil {
		t.Fatalf("Resolve without a team reader: %v", err)
	}
	// ... and a Team caller with no reader is a wiring bug, not "own only"
	if _, err := leadscope.Resolve(t.Context(), nil, tid, leadscope.Input{MembershipID: me, Team: true}); err == nil {
		t.Fatal("Team without a reader must be an error")
	}
}

func TestResolve_HierarchyErrorPropagates(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	_, err := leadscope.Resolve(t.Context(), &fakeTeam{err: boom}, tid, leadscope.Input{MembershipID: me, Team: true})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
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
	leads := fakeLeads{assignee: map[string]string{"l1": me, "l2": report, "l3": peer}}
	team := &fakeTeam{under: map[string][]string{me: {me, report}}}

	all, _ := leadscope.Resolve(t.Context(), team, tid, leadscope.Input{MembershipID: me, All: true})
	ids, restricted, err := all.LeadFilter(t.Context(), leads, tid)
	if err != nil || restricted || ids != nil {
		t.Fatalf("all: ids=%v restricted=%v err=%v, want no restriction", ids, restricted, err)
	}

	tm, _ := leadscope.Resolve(t.Context(), team, tid, leadscope.Input{MembershipID: me, Team: true})
	ids, restricted, err = tm.LeadFilter(t.Context(), leads, tid)
	if err != nil || !restricted || !slices.Equal(ids, []string{"l1", "l2"}) {
		t.Fatalf("team: ids=%v restricted=%v err=%v, want l1 l2 restricted", ids, restricted, err)
	}

	own, _ := leadscope.Resolve(t.Context(), team, tid, leadscope.Input{MembershipID: peer})
	ids, restricted, _ = own.LeadFilter(t.Context(), leads, tid)
	if !restricted || !slices.Equal(ids, []string{"l3"}) {
		t.Fatalf("own: ids=%v restricted=%v, want l3 restricted", ids, restricted)
	}

	// a scope with nobody in it is restricted to NOTHING, not unrestricted
	var none leadscope.Scope
	ids, restricted, _ = none.LeadFilter(t.Context(), leads, tid)
	if !restricted || len(ids) != 0 {
		t.Fatalf("zero scope: ids=%v restricted=%v, want restricted to nothing", ids, restricted)
	}
}

// Review G4 scope M-5 and M-1: a lead that does not exist is not "unassigned". A scope that sees the
// unassigned pool still does not see an unknown lead id, and LeadAccess says whether the lead was
// found at all, even for the whole-company scope (quotation create answers 404 lead_not_found for it).
func TestLeadAccess_UnknownLeadIsNotUnassigned(t *testing.T) {
	t.Parallel()
	leads := fakeLeads{assignee: map[string]string{"l1": me, "unassigned": ""}}
	team := &fakeTeam{under: map[string][]string{me: {me}}}
	pool, _ := leadscope.Resolve(t.Context(), team, tid, leadscope.Input{MembershipID: me, Team: true, Unassigned: true})
	if ok, err := pool.CanSeeLead(t.Context(), leads, tid, "missing"); err != nil || ok {
		t.Errorf("CanSeeLead(unknown) with the unassigned pool = %v, %v, want false", ok, err)
	}
	if ok, _ := pool.CanSeeLead(t.Context(), leads, tid, "unassigned"); !ok {
		t.Error("the unassigned pool sees a real unassigned lead")
	}
	all, _ := leadscope.Resolve(t.Context(), team, tid, leadscope.Input{MembershipID: me, All: true})
	for id, want := range map[string]struct{ found, visible bool }{
		"l1": {true, true}, "unassigned": {true, true}, "missing": {false, false},
	} {
		found, visible, err := all.LeadAccess(t.Context(), leads, tid, id)
		if err != nil || found != want.found || visible != want.visible {
			t.Errorf("all.LeadAccess(%s) = found %v visible %v, %v, want %+v", id, found, visible, err, want)
		}
	}
	own, _ := leadscope.Resolve(t.Context(), team, tid, leadscope.Input{MembershipID: me})
	if found, visible, _ := own.LeadAccess(t.Context(), leads, tid, "l1"); !found || !visible {
		t.Error("own scope sees its own lead")
	}
	if found, visible, _ := own.LeadAccess(t.Context(), fakeLeads{assignee: map[string]string{"x": peer}}, tid, "x"); !found || visible {
		t.Error("a found lead of someone else is found and not visible")
	}
}

// MemberCount answers the number of assignees in scope without the defensive copy Members makes.
func TestMemberCount(t *testing.T) {
	t.Parallel()
	team := &fakeTeam{under: map[string][]string{me: {me, report}}}
	scope, err := leadscope.Resolve(t.Context(), team, tid, leadscope.Input{MembershipID: me, Team: true})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := scope.MemberCount(), len(scope.Members()); got != want || got != 2 {
		t.Errorf("MemberCount = %d, Members = %d, want 2", got, want)
	}
	if got := leadscope.All().MemberCount(); got != 0 {
		t.Errorf("the whole-company scope lists no members, MemberCount = %d", got)
	}
}

func TestCanSeeLead(t *testing.T) {
	t.Parallel()
	leads := fakeLeads{assignee: map[string]string{"l1": me, "l2": report, "l3": peer, "unassigned": ""}}
	team := &fakeTeam{under: map[string][]string{me: {me, report}}}
	lead, _ := leadscope.Resolve(t.Context(), team, tid, leadscope.Input{MembershipID: me, Team: true})
	for id, want := range map[string]bool{"l1": true, "l2": true, "l3": false, "unassigned": false, "missing": false} {
		got, err := lead.CanSeeLead(t.Context(), leads, tid, id)
		if err != nil || got != want {
			t.Errorf("CanSeeLead(%s) = %v, %v, want %v", id, got, err, want)
		}
	}
	all, _ := leadscope.Resolve(t.Context(), team, tid, leadscope.Input{MembershipID: me, All: true})
	if ok, _ := all.CanSeeLead(t.Context(), leads, tid, "unassigned"); !ok {
		t.Error("an unrestricted scope sees every lead, even an unassigned one")
	}
}
