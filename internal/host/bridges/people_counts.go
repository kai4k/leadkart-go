// people_counts.go — People's read of Analytics (a member's activity figures) and Tasks (their task
// figures), for daily reports, monthly reviews and the team page.
package bridges

import (
	"context"
	"time"

	analyticsquery "github.com/leadkart/leadkart-go/internal/analytics/app/query"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	peoplequery "github.com/leadkart/leadkart-go/internal/people/app/query"
	"github.com/leadkart/leadkart-go/internal/people/domain/dailyreport"
	tasksquery "github.com/leadkart/leadkart-go/internal/tasks/app/query"
)

// PeopleDayCounts answers dailyreport.CountsReader from Analytics' per-member totals.
type PeopleDayCounts struct {
	Totals analyticsquery.MemberDayTotalsHandler
}

var _ dailyreport.CountsReader = PeopleDayCounts{}

// Range satisfies dailyreport.CountsReader.
func (b PeopleDayCounts) Range(ctx context.Context, tenantID tenancy.ID, members []string, from, to, asOf time.Time) (map[string]dailyreport.Counts, error) {
	got, err := b.Totals.Handle(ctx, analyticsquery.MemberDayTotals{TenantID: tenantID, Members: members, From: from, To: to, AsOf: asOf})
	if err != nil {
		return nil, err
	}
	out := make(map[string]dailyreport.Counts, len(got))
	for m, c := range got {
		out[m] = dailyreport.Counts{
			Calls: c.Calls, CallsConnected: c.CallsConnected, LeadsTouched: c.LeadsTouched, LeadsConverted: c.Conversions,
			FollowUpsDue: c.FollowupsDue, FollowUpsOnTime: c.FollowupsOnTime, FollowUpsLate: c.FollowupsLate,
			FollowUpsMissed: c.FollowupsMissed, OpenOverdueFollowUps: c.OpenOverdueFollowUps,
			Quotations: c.Quotations, Orders: c.Orders, OrdersPaise: c.OrdersPaise,
			CollectedPaise: c.CollectionsPaise, TasksCompleted: c.TasksCompleted,
		}
	}
	return out, nil
}

// PeopleTaskCounts answers People's TaskCounts from the Tasks read handlers.
type PeopleTaskCounts struct {
	Assigned tasksquery.CountsByAssigneeHandler
	Review   tasksquery.CountToReviewHandler
}

var _ peoplequery.TaskCounts = PeopleTaskCounts{}

// ByAssignee satisfies peoplequery.TaskCounts.
func (b PeopleTaskCounts) ByAssignee(ctx context.Context, tenantID tenancy.ID, members []string) (map[string]peoplequery.TaskCount, error) {
	got, err := b.Assigned.Handle(ctx, tasksquery.CountsByAssigneeQuery{TenantID: tenantID, Members: members})
	if err != nil {
		return nil, err
	}
	out := make(map[string]peoplequery.TaskCount, len(got))
	for m, c := range got {
		out[m] = peoplequery.TaskCount{Open: int(c.Open), Overdue: int(c.Overdue), InReview: int(c.InReview)}
	}
	return out, nil
}

// ToReview satisfies peoplequery.TaskCounts.
func (b PeopleTaskCounts) ToReview(ctx context.Context, tenantID tenancy.ID, reviewer string) (int64, error) {
	return b.Review.Handle(ctx, tasksquery.CountToReviewQuery{TenantID: tenantID, Reviewer: reviewer})
}
