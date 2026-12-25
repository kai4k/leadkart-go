package ports

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/dispatch/app"
)

func TestDispatchRegisterExport_RechecksTheOrderScope(t *testing.T) {
	t.Parallel()
	orders := permission.IdentityPermissions.Orders.Orders
	require.ElementsMatch(t, []string{orders.ReadAll, orders.ReadTeam}, registerReport(nil, app.Application{}, nil).Builder(nil).IfHeld)
}
