package host_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/dispatchrequest"
)

// The dispatch saga's refusal codes cross three modules as strings (Inventory's refusal, Orders' reason, Dispatch's
// failure code), and a code one side does not know is dead-lettered. This is the one place that compares the three
// closed lists, so none can change without the others (design X4E §2; carried from the X4E-2 review, which pinned
// Inventory's list as literals).
//
// Orders refuses three cases of its own before Inventory is asked (the dispatch gate is one); every other reason is
// Inventory's.
var ordersOwnReasons = []string{"order_not_invoiced", "order_not_dispatchable", "payment_gate_not_met"}

func ordersReasons() []string {
	var out []string
	for _, r := range dispatchrequest.Reasons() {
		out = append(out, r.String())
	}
	slices.Sort(out)
	return out
}

func TestDispatchReasons_InventorysShipRefusalsAreOrdersClosedListLessItsOwn(t *testing.T) {
	t.Parallel()
	var inventory []string
	for _, r := range stockrequest.ReasonsOf(stockrequest.KindOrderShipment) {
		inventory = append(inventory, string(r))
	}
	var want []string
	for _, r := range ordersReasons() {
		if !slices.Contains(ordersOwnReasons, r) {
			want = append(want, r)
		}
	}
	slices.Sort(inventory)
	require.Equal(t, want, inventory, "Inventory's shipment refusal reasons must be exactly the Orders reasons that are not Orders' own")
	for _, r := range inventory {
		_, err := dispatchrequest.ParseReason(r)
		require.NoError(t, err, "Orders must accept Inventory's reason %q", r)
	}
}

func TestDispatchReasons_DispatchsFailureCodesAreOrdersClosedList(t *testing.T) {
	t.Parallel()
	var codes []string
	for _, c := range consignmentnote.FailureCodes() {
		codes = append(codes, c.String())
	}
	slices.Sort(codes)
	require.Equal(t, ordersReasons(), codes, "a refusal Orders can send must be a failure code the note can keep, and no other")
	for _, r := range ordersReasons() {
		_, err := consignmentnote.ParseFailureCode(r)
		require.NoError(t, err, "Dispatch must accept Orders' reason %q", r)
	}
}
