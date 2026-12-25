package ports

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	cmdquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
)

func TestCRMReportExports_RecheckTheLeadScope(t *testing.T) {
	t.Parallel()
	leads := permission.IdentityPermissions.Crm.Leads
	for _, held := range [][]string{
		funnelReport(nil, app.Application{}).Builder(nil).IfHeld,
		lostReasonsReport(nil, app.Application{}).Builder(nil).IfHeld,
		leadAgeingReport(nil, app.Application{}, nil).Builder(nil).IfHeld,
		callsByHourReport(nil, app.Application{}).Builder(nil).IfHeld,
	} {
		require.ElementsMatch(t, []string{leads.ReadAll, leads.ReadTeam, leads.ReadUnassigned}, held)
	}
}

// noNeighbours answers the business day and member names an empty calls page asks for.
type noNeighbours struct{}

func (noNeighbours) OffsetMinutes(context.Context, tenancy.ID) (int, error) { return 0, nil }

func (noNeighbours) MemberNames(context.Context, tenancy.ID, []string) (map[string]string, error) {
	return map[string]string{}, nil
}

// scopeRecorder is a report reader that keeps the lead scope the calls list was asked with.
type scopeRecorder struct {
	cmdquery.ReportReader
	asked *[]cmdquery.ListCallsQuery
}

func (s scopeRecorder) CompanyCalls(_ context.Context, q cmdquery.ListCallsQuery) (pagination.Page[cmdquery.CompanyCall], error) {
	*s.asked = append(*s.asked, q)
	return pagination.Page[cmdquery.CompanyCall]{}, nil
}

func TestListCalls_FollowsTheLeadScope(t *testing.T) {
	t.Parallel()
	w, _ := historyWorld(t)
	var asked []cmdquery.ListCallsQuery
	w.app.Queries.Reports = cmdquery.NewReports(scopeRecorder{asked: &asked}, noNeighbours{}, noNeighbours{})
	h := handleListCalls(silentLog(), w.app)
	target := "/?from=2026-11-01&to=2026-11-30&lead_id=" + w.leadID

	rec := w.get(t, h, w.other, target)
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.Contains(t, rec.Body.String(), `"lead_not_found"`)
	require.Empty(t, asked, "a lead the rep cannot see is refused before the calls are read")

	rec = w.get(t, h, w.owner, target)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, []string{w.owner}, asked[0].LeadScope)
}
