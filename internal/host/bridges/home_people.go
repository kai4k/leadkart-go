// home_people.go — the Home's read of People: the caller's day and the decisions waiting for them,
// under the same rules as People's own pages.
package bridges

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	homequery "github.com/leadkart/leadkart-go/internal/home/app/query"
	peoplequery "github.com/leadkart/leadkart-go/internal/people/app/query"
)

// HomePeople answers the Home's PeopleFacts from People's handlers.
type HomePeople struct {
	Today   peoplequery.TodayHandler
	Reports peoplequery.Reports
	// Deciders is People's own rule for whose items the caller decides.
	Deciders func(context.Context, tenancy.ID) (peoplequery.Deciders, error)
}

var _ homequery.PeopleFacts = HomePeople{}

// Workday satisfies homequery.PeopleFacts.
func (b HomePeople) Workday(ctx context.Context, tenantID tenancy.ID, member string) (homefacts.Workday, error) {
	day, err := b.Today.Handle(ctx, peoplequery.TodayQuery{TenantID: tenantID, Member: member})
	if err != nil {
		return homefacts.Workday{}, err
	}
	report, err := b.Reports.Today(ctx, peoplequery.ReportTodayQuery{TenantID: tenantID, Member: member})
	if err != nil {
		return homefacts.Workday{}, err
	}
	out := homefacts.Workday{
		State: day.State, StartedAt: day.Day.StartedAt, EndedAt: day.Day.EndedAt,
		WorkedMinutes: day.Day.WorkedMinutes, Late: day.Day.LateMinutes > 0, ReportMode: string(report.Mode),
	}
	if report.Report != nil {
		out.ReportState = string(report.Report.State)
	}
	return out, nil
}

// PendingDecisions satisfies homequery.PeopleFacts.
func (b HomePeople) PendingDecisions(ctx context.Context, tenantID tenancy.ID) (homefacts.PeopleDecisions, error) {
	mine, err := b.Deciders(ctx, tenantID)
	if err != nil {
		return homefacts.PeopleDecisions{}, err
	}
	got, err := b.Reports.Pending(ctx, tenantID, mine)
	if err != nil {
		return homefacts.PeopleDecisions{}, err
	}
	return homefacts.PeopleDecisions{Leave: got.Leave, Corrections: got.Corrections, Reports: got.Reports}, nil
}
