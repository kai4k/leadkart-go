package leadscope_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
)

func TestResolveReach(t *testing.T) {
	t.Parallel()
	const above = "0190a000-0000-7000-8000-00000000000d"
	// me manages report; peer sits beside me, above sits over me
	mine := subtree([]string{me, report})
	type member struct {
		id   string
		rank int
	}
	tests := []struct {
		name   string
		in     leadscope.ReachInput
		covers map[member]bool
	}{
		{"a team writer reaches the members under them, never themself, never a peer or a senior",
			leadscope.ReachInput{MembershipID: me, Team: true, Rank: 20},
			map[member]bool{{report, 50}: true, {me, 20}: false, {peer, 50}: false, {above, 15}: false}},
		{"a company-wide writer reaches the members they strictly outrank",
			leadscope.ReachInput{MembershipID: me, Company: true, Rank: 10},
			map[member]bool{{peer, 50}: true, {above, 15}: true, {report, 10}: false, {me, 10}: false, {peer, 0}: false}},
		{"the owner reaches everyone below them, not another owner",
			leadscope.ReachInput{MembershipID: me, Company: true, Rank: 0},
			map[member]bool{{peer, 10}: true, {report, 99}: true, {above, 0}: false}},
		{"platform staff reach any member",
			leadscope.ReachInput{MembershipID: me, AnyRank: true},
			map[member]bool{{peer, 0}: true, {report, 50}: true}},
		{"no tier reaches nobody",
			leadscope.ReachInput{MembershipID: me, Rank: 0},
			map[member]bool{{report, 50}: false, {peer, 99}: false}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := leadscope.ResolveReach(tt.in, mine)
			for m, want := range tt.covers {
				if got := r.Covers(m.id, m.rank); got != want {
					t.Errorf("Covers(%s, rank %d) = %v, want %v", m.id, m.rank, got, want)
				}
			}
		})
	}
}

// The caller reads a subtree only for the team tier with nothing wider and a usable identity.
func TestReachInput_TeamRoot(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		in   leadscope.ReachInput
		want string
	}{
		"team":                {leadscope.ReachInput{MembershipID: me, Team: true}, me},
		"company needs none":  {leadscope.ReachInput{MembershipID: me, Company: true, Team: true}, ""},
		"any rank needs none": {leadscope.ReachInput{MembershipID: me, AnyRank: true, Team: true}, ""},
		"no tier":             {leadscope.ReachInput{MembershipID: me}, ""},
		"no usable identity":  {leadscope.ReachInput{MembershipID: "x", Team: true}, ""},
	} {
		if got := tc.in.TeamRoot(); got != tc.want {
			t.Errorf("%s: TeamRoot = %q, want %q", name, got, tc.want)
		}
	}
}

func TestResolveReach_TheZeroReachCoversNobody(t *testing.T) {
	t.Parallel()
	var zero leadscope.Reach
	if zero.Any() || zero.Covers(report, 99) {
		t.Error("the zero reach covers nobody")
	}
	r := leadscope.ResolveReach(leadscope.ReachInput{MembershipID: me, Team: true}, nil)
	if r.Any() || len(r.Team()) != 0 {
		t.Errorf("a team writer with nobody under them reaches nobody: %+v", r)
	}
	// a tree handed to an input with no team tier widens nothing
	if r := leadscope.ResolveReach(leadscope.ReachInput{MembershipID: me}, subtree([]string{me, report})); r.Any() {
		t.Errorf("no tier must not take in a subtree it did not ask for: %+v", r)
	}
}
