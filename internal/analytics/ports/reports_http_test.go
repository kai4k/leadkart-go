package ports

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/analytics/app"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
)

// A file built with a wider scope must not be served once it shrinks: the download re-checks these.
func TestReports_DownloadRechecksTheScopePermissions(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	for _, got := range [][]string{
		complianceReport(nil, app.Application{}).Builder(nil).IfHeld,
		repActivityReport(nil, app.Application{}).Builder(nil).IfHeld,
		leadSourceReport(nil, app.Application{}).Builder(nil).IfHeld,
		marketplaceReport(nil, app.Application{}).Builder(nil).IfHeld,
	} {
		require.ElementsMatch(t, []string{p.Meta.TenantAdmin, p.Reports.Performance.View, p.Reports.Performance.ViewTeam}, got)
	}
}

func TestReports_ColumnsRender(t *testing.T) {
	t.Parallel()
	require.NoError(t, tablehttp.CheckColumns(complianceColumns(0)))
	require.NoError(t, tablehttp.CheckColumns(repActivityColumns(0)))
	require.NoError(t, tablehttp.CheckColumns(leadSourceColumns(0)))
	require.NoError(t, tablehttp.CheckColumns(marketplaceColumns(0)))
}
