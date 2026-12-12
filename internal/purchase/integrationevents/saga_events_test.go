package integrationevents_test

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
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
		{integrationevents.GoodsReceiptRecordedV1{}, "purchase.goods_receipt_recorded.v1"},
		{integrationevents.GoodsReceiptFailedV1{}, "purchase.goods_receipt_failed.v1"},
		{integrationevents.DebitNoteRecordedV1{}, "purchase.debit_note_recorded.v1"},
		{integrationevents.DebitNoteFailedV1{}, "purchase.debit_note_failed.v1"},
		{integrationevents.POReceiptReversedV1{}, "purchase.po_receipt_reversed.v1"},
		{integrationevents.BillDebitReversedV1{}, "purchase.bill_debit_reversed.v1"},
	} {
		t.Run(tc.topic, func(t *testing.T) {
			t.Parallel()
			require.True(t, inCatalogue[reflect.TypeOf(tc.event)], "%T is not registered", tc.event)
			require.Equal(t, tc.topic, tc.event.Topic())
		})
	}
}

// A failure names who asked for the work that failed, so a later subscriber can tell them (the schema freezes
// at X6: the field costs nothing now).
func TestGoodsReceiptFailedV1_NamesWhoRequestedIt(t *testing.T) {
	t.Parallel()
	field, ok := reflect.TypeOf(integrationevents.GoodsReceiptFailedV1{}).FieldByName("RequestedByMembership")
	require.True(t, ok)
	require.Equal(t, "requested_by_membership", field.Tag.Get("json"))
}

func TestDebitNoteFailedV1_NamesWhoRequestedIt(t *testing.T) {
	t.Parallel()
	field, ok := reflect.TypeOf(integrationevents.DebitNoteFailedV1{}).FieldByName("RequestedByMembership")
	require.True(t, ok)
	require.Equal(t, "requested_by_membership", field.Tag.Get("json"))
}
