package integrationevents_test

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

// The saga contracts of design X4E (§2 to §4): every event is in the catalogue, so the event-schema gate
// pins its wire shape, and its topic is the exact string the design names.
func TestSagaEvents_AreInTheCatalogueWithTheirTopics(t *testing.T) {
	t.Parallel()
	inCatalogue := map[reflect.Type]bool{}
	for _, e := range integrationevents.Catalogue() {
		inCatalogue[reflect.TypeOf(e)] = true
	}
	for _, tc := range []struct {
		event integrationevents.Event
		topic string
	}{
		{integrationevents.OrderStockShippedV1{}, "inventory.order_stock_shipped.v1"},
		{integrationevents.OrderStockShipRefusedV1{}, "inventory.order_stock_ship_refused.v1"},
		{integrationevents.PurchasedStockReceivedV1{}, "inventory.purchased_stock_received.v1"},
		{integrationevents.PurchasedStockRefusedV1{}, "inventory.purchased_stock_refused.v1"},
		{integrationevents.StockReturnedToMakerV1{}, "inventory.stock_returned_to_maker.v1"},
		{integrationevents.StockReturnRefusedV1{}, "inventory.stock_return_refused.v1"},
		{integrationevents.OrderStockReleasedV1{}, "inventory.order_stock_released.v1"},
	} {
		t.Run(tc.topic, func(t *testing.T) {
			t.Parallel()
			require.True(t, inCatalogue[reflect.TypeOf(tc.event)], "%T is not registered", tc.event)
			require.Equal(t, tc.topic, tc.event.Topic())
		})
	}
}
