package integrationevents_test

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/dispatch/integrationevents"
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
		{integrationevents.ConsignmentDispatchRequestedV1{}, "dispatch.consignment_dispatch_requested.v1"},
		{integrationevents.ConsignmentDispatchFailedV1{}, "dispatch.consignment_dispatch_failed.v1"},
	} {
		t.Run(tc.topic, func(t *testing.T) {
			t.Parallel()
			require.True(t, inCatalogue[reflect.TypeOf(tc.event)], "%T is not registered", tc.event)
			require.Equal(t, tc.topic, tc.event.Topic())
		})
	}
}

// The dispatched fact names the attempt that produced it, so a late event of an older attempt is told apart.
func TestConsignmentNoteDispatchedV1_CarriesTheAttemptID(t *testing.T) {
	t.Parallel()
	field, ok := reflect.TypeOf(integrationevents.ConsignmentNoteDispatchedV1{}).FieldByName("AttemptID")
	require.True(t, ok)
	require.Equal(t, `attempt_id`, field.Tag.Get("json"))
}

// A failure names who asked for the work that failed, so a later subscriber can tell them (the schema freezes
// at X6: the field costs nothing now).
func TestConsignmentDispatchFailedV1_NamesWhoRequestedIt(t *testing.T) {
	t.Parallel()
	field, ok := reflect.TypeOf(integrationevents.ConsignmentDispatchFailedV1{}).FieldByName("RequestedByMembership")
	require.True(t, ok)
	require.Equal(t, "requested_by_membership", field.Tag.Get("json"))
}
