package bridges

import (
	"context"
	"fmt"
	"time"

	analyticsquery "github.com/leadkart/leadkart-go/internal/analytics/app/query"
	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// HomePerformance answers the Home's manager widgets with Analytics' own queries.
type HomePerformance struct {
	Ranking    analyticsquery.GetLeaderboardHandler
	Scorecards analyticsquery.GetScorecardsHandler
}

// Leaderboard is the company sales board, as GET /reports/leaderboard?board=company ranks it.
func (b HomePerformance) Leaderboard(ctx context.Context, tenantID tenancy.ID, caller string, from, to time.Time, names bool) (homefacts.Leaderboard, error) {
	got, err := b.Ranking.Handle(ctx, analyticsquery.GetLeaderboardQuery{
		TenantID: tenantID, CallerID: caller, Scope: leadscope.All(), Metric: analyticsquery.BoardSales,
		Period: reportperiod.Period{From: from, To: to}, Board: analyticsquery.BoardCompany, PageSize: homeBoardRows, Names: names,
	})
	if err != nil {
		return homefacts.Leaderboard{}, fmt.Errorf("home performance: leaderboard: %w", err)
	}
	out := homefacts.Leaderboard{Of: got.Of}
	for _, e := range got.Entries {
		out.Entries = append(out.Entries, homefacts.Ranking(e))
	}
	if got.Me != nil {
		me := homefacts.Ranking(*got.Me)
		out.Me = &me
	}
	return out, nil
}

// TeamCalls is each active member's own calls of the day, from the scorecards of the scope.
func (b HomePerformance) TeamCalls(ctx context.Context, tenantID tenancy.ID, caller string, scope leadscope.Scope, day time.Time) ([]homefacts.MemberCalls, error) {
	got, err := b.Scorecards.Handle(ctx, analyticsquery.GetScorecardsQuery{
		TenantID: tenantID, CallerID: caller, Scope: scope, Period: reportperiod.Period{From: day, To: day},
	})
	if err != nil {
		return nil, fmt.Errorf("home performance: team calls: %w", err)
	}
	out := []homefacts.MemberCalls{}
	for _, n := range got.Nodes {
		if n.Active && !n.Left {
			out = append(out, homefacts.MemberCalls{MembershipID: n.MembershipID, Name: n.Name, Calls: n.Own.Calls, Connected: n.Own.CallsConnected})
		}
	}
	return out, nil
}

const homeBoardRows = 5
