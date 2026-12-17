package integrationevents_test

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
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
		{integrationevents.OrderDispatchStartedV1{}, "orders.order_dispatch_started.v1"},
		{integrationevents.OrderDispatchedV1{}, "orders.order_dispatched.v1"},
		{integrationevents.OrderDispatchRefusedV1{}, "orders.order_dispatch_refused.v1"},
		{integrationevents.OrderReopenedV1{}, "orders.order_reopened.v1"},
	} {
		t.Run(tc.topic, func(t *testing.T) {
			t.Parallel()
			require.True(t, inCatalogue[reflect.TypeOf(tc.event)], "%T is not registered", tc.event)
			require.Equal(t, tc.topic, tc.event.Topic())
		})
	}
}
