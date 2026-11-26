package leadscope_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

const (
	me     = "0190a000-0000-7000-8000-00000000000a"
	report = "0190a000-0000-7000-8000-00000000000b"
	peer   = "0190a000-0000-7000-8000-00000000000c"
	tid    = tenancy.ID("0190a000-0000-7000-8000-0000000000ff")
)

type fakeTeam struct {
	under map[string][]string
	err   error
	calls int
}

func (f *fakeTeam) ListSubordinateMembershipIDs(_ context.Context, _ tenancy.ID, id string) ([]string, error) {
	f.calls++
	return f.under[id], f.err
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

func (f fakeLeads) AssigneeOf(_ context.Context, _ tenancy.ID, lead string) (string, error) {
	return f.assignee[lead], f.err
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
