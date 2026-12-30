package query_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/home/app/query"
	"github.com/leadkart/leadkart-go/internal/home/domain/memberlayout"
)

type fakeLayouts struct{ stored *memberlayout.Layout }

func (f *fakeLayouts) GetByKeys(_ context.Context, tenantID tenancy.ID, member, kind string) (*memberlayout.MemberLayout, error) {
	if f.stored == nil {
		return memberlayout.UnmarshalMemberLayoutFromDB(tenantID, member, kind, memberlayout.Layout{Reset: true}, 0, time.Time{}), nil
	}
	return memberlayout.UnmarshalMemberLayoutFromDB(tenantID, member, kind, *f.stored, 1, time.Time{}), nil
}

type fakeBoard struct{ scope homefacts.OwnerScope }

func (f *fakeBoard) TeamOverdue(context.Context, tenancy.ID, homefacts.OwnerScope, time.Time, int) (homefacts.AssigneeCounts, error) {
	return homefacts.AssigneeCounts{Total: 3, Rows: []homefacts.AssigneeCount{{MembershipID: "m-1", Count: 3}}}, nil
}

func (f *fakeBoard) LeadPool(context.Context, tenancy.ID, time.Time) (homefacts.LeadPool, error) {
	return homefacts.LeadPool{Count: 4, NewToday: 1}, nil
}

func (f *fakeBoard) HotNotCalled(context.Context, tenancy.ID, homefacts.OwnerScope, time.Time, int) (homefacts.HotLeads, error) {
	return homefacts.HotLeads{}, nil
}

func (f *fakeBoard) LeadLoad(context.Context, tenancy.ID, homefacts.OwnerScope, int) (homefacts.AssigneeCounts, error) {
	return homefacts.AssigneeCounts{}, nil
}

func (f *fakeBoard) Pipeline(_ context.Context, _ tenancy.ID, s homefacts.OwnerScope, _, _ time.Time) (homefacts.Pipeline, error) {
	f.scope = s
	return homefacts.Pipeline{Converted: 2}, nil
}

type fakePerformance struct{ named bool }

func (f *fakePerformance) Leaderboard(_ context.Context, _ tenancy.ID, _ string, _, _ time.Time, names bool) (homefacts.Leaderboard, error) {
	f.named = names
	return homefacts.Leaderboard{Of: 1}, nil
}

func (f *fakePerformance) TeamCalls(context.Context, tenancy.ID, string, leadscope.Scope, time.Time) ([]homefacts.MemberCalls, error) {
	return []homefacts.MemberCalls{
		{MembershipID: "m-good", Calls: 10, Connected: 8},
		{MembershipID: "m-idle"},
		{MembershipID: "m-poor", Calls: 10, Connected: 1},
	}, nil
}

func TestExtras_AreOptIn_AndOwnFiguresNeedNoPermission(t *testing.T) {
	t.Parallel()
	perf, board := &fakePerformance{}, &fakeBoard{}
	s := askWith(t, deps{pf: perf, b: board}, query.KindRep)
	require.Nil(t, s.Widgets.Pipeline, "not placed, not computed")
	require.Equal(t, []string{"pipeline", "leaderboard"}, s.Addable)

	placed := &memberlayout.Layout{Lanes: [][]string{{"pipeline", "leaderboard", "team_follow_ups"}}}
	s = askWith(t, deps{pf: perf, b: board, ly: &fakeLayouts{stored: placed}}, query.KindRep)
	require.NotNil(t, s.Widgets.Pipeline)
	require.NotNil(t, s.Widgets.Leaderboard)
	require.Nil(t, s.Widgets.TeamFollowUps, "placing a widget grants nothing")
	require.False(t, perf.named, "no leaderboard permission: only the caller's own place")
	require.True(t, board.scope.Restricted, "an unbound lead scope reaches nothing, never the company")
	require.Empty(t, board.scope.Members)

	placed.Hidden = []string{"pipeline"}
	s = askWith(t, deps{pf: perf, b: board, ly: &fakeLayouts{stored: placed}}, query.KindRep, "reports.leaderboard.view")
	require.Nil(t, s.Widgets.Pipeline)
	require.True(t, perf.named)
}

func TestExtras_OwnersDefaultBoard(t *testing.T) {
	t.Parallel()
	s := askWith(t, deps{}, query.KindOwner)
	require.NotNil(t, s.Widgets.Pipeline)
	require.NotNil(t, s.Widgets.Leaderboard)
	require.NotNil(t, s.Layout)
}

func TestExtras_MemberIDsStayInPageState(t *testing.T) {
	t.Parallel()
	placed := &memberlayout.Layout{Lanes: [][]string{{"team_follow_ups", "lead_pool", "team_activity"}}}
	s := askWith(t, deps{ly: &fakeLayouts{stored: placed}}, query.KindOwner,
		"crm.leads.read_team", "crm.leads.read_unassigned", "reports.performance.view_team")

	require.Equal(t, int64(4), s.Widgets.LeadPool.Count)
	require.Equal(t, []string{"m-1"}, s.Widgets.TeamFollowUps.Members[0].Drill.PageState.Members)
	ids := []string{}
	for _, m := range s.Widgets.TeamActivity.Members {
		ids = append(ids, m.PersonID)
	}
	require.Equal(t, []string{"m-idle", "m-poor"}, ids, "lowest connected rate first")

	for _, d := range []query.Drill{s.Widgets.TeamFollowUps.Members[0].Drill, s.Widgets.TeamActivity.Members[0].Drill} {
		filters, err := json.Marshal(d.Filters)
		require.NoError(t, err)
		require.NotContains(t, string(filters), "m-")
	}
}
