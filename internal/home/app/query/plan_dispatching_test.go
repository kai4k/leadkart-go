package query_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/home/app/query"
)

// X4E-3: an order a dispatch attempt holds (dispatching) is still in the invoiced queue: it is read with
// the other waiting states and counted in the orders station.
func TestPlan_DispatchQueueCountsDispatching(t *testing.T) {
	t.Parallel()
	f := ownerScenario()
	f.o.queues["dispatching"] = homefacts.WaitingOrders{Total: 3, OverCutoff: 1}

	s := askAs(t, f, query.KindOwner, everything...)

	var orders query.Station
	for _, st := range s.Widgets.Campus.Stations {
		if st.Key == "orders" {
			orders = st
		}
	}
	require.EqualValues(t, 16, orders.Count, "13 waiting plus the 3 dispatching")
	require.EqualValues(t, 4, orders.Attention)
	require.Contains(t, f.o.gotStates, "dispatching", "the queues read asks for it")
}
