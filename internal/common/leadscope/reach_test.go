package leadscope_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
)

func TestResolveReach(t *testing.T) {
	t.Parallel()
	const above = "0190a000-0000-7000-8000-00000000000d"
	// me manages report; peer sits beside me, above sits over me
	team := &fakeTeam{under: map[string][]string{me: {me, report}}}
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
			r, err := leadscope.ResolveReach(t.Context(), team, tid, tt.in)
			if err != nil {
				t.Fatal(err)
			}
			for m, want := range tt.covers {
				if got := r.Covers(m.id, m.rank); got != want {
					t.Errorf("Covers(%s, rank %d) = %v, want %v", m.id, m.rank, got, want)
				}
			}
		})
	}
}

func TestResolveReach_TeamNeedsAReaderAndTheZeroReachCoversNobody(t *testing.T) {
	t.Parallel()
	if _, err := leadscope.ResolveReach(t.Context(), nil, tid, leadscope.ReachInput{MembershipID: me, Team: true}); err == nil {
		t.Error("a team reach without a reader is a wiring error")
	}
	var zero leadscope.Reach
	if zero.Any() || zero.Covers(report, 99) {
		t.Error("the zero reach covers nobody")
	}
	r, err := leadscope.ResolveReach(t.Context(), &fakeTeam{}, tid, leadscope.ReachInput{MembershipID: me, Team: true})
	if err != nil || r.Any() || len(r.Team()) != 0 {
		t.Errorf("a team writer with nobody under them reaches nobody: %+v %v", r, err)
	}
}
