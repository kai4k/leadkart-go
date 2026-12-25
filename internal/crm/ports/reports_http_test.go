package ports

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/crm/app"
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
