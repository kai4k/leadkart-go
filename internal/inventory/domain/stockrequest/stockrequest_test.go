package stockrequest_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
)

var at = time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)

func newIDs() (stockrequest.ID, tenant.ID, membership.ID) {
	return stockrequest.ID(ids.NewV7().String()), tenant.ID(ids.NewV7().String()), membership.ID(ids.NewV7().String())
}

func TestNewDone_RecordsTheAnswer(t *testing.T) {
	t.Parallel()
	id, tid, actor := newIDs()
	r, err := stockrequest.NewDone(id, tid, stockrequest.KindOrderShipment, "order-1", []byte(`{"batch_count":2}`), actor, at)
	require.NoError(t, err)
	require.Equal(t, id, r.ID())
	require.Equal(t, tid, r.TenantID())
	require.Equal(t, stockrequest.KindOrderShipment, r.Kind())
	require.Equal(t, "order-1", r.SourceID())
	require.Equal(t, stockrequest.OutcomeDone, r.Outcome())
	require.Empty(t, r.Reason())
	require.JSONEq(t, `{"batch_count":2}`, string(r.Answer()))
	require.Equal(t, actor, r.Actor())
	require.Equal(t, at, r.DecidedAt())
}

func TestNewDone_RefusesWhatItCannotRecord(t *testing.T) {
	t.Parallel()
	id, tid, actor := newIDs()
	for name, c := range map[string]struct {
		id     stockrequest.ID
		kind   stockrequest.Kind
		source string
		answer []byte
	}{
		"no id":        {"", stockrequest.KindMakerReturn, "n", []byte(`{}`)},
		"unknown kind": {id, "other", "n", []byte(`{}`)},
		"no source":    {id, stockrequest.KindMakerReturn, "", []byte(`{}`)},
		"no answer":    {id, stockrequest.KindMakerReturn, "n", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := stockrequest.NewDone(c.id, tid, c.kind, c.source, c.answer, actor, at)
			require.ErrorIs(t, err, stockrequest.ErrInvalid)
		})
	}
}

func TestNewRefused_NeedsAReasonFromTheKindsClosedList(t *testing.T) {
	t.Parallel()
	id, tid, actor := newIDs()
	for name, c := range map[string]struct {
		kind   stockrequest.Kind
		reason stockrequest.Reason
		ok     bool
	}{
		"ship, not held":          {stockrequest.KindOrderShipment, stockrequest.ReasonOrderStockNotHeld, true},
		"ship, mismatch":          {stockrequest.KindOrderShipment, stockrequest.ReasonOrderStockMismatch, true},
		"ship, expired":           {stockrequest.KindOrderShipment, stockrequest.ReasonOrderStockExpired, true},
		"receipt, not found":      {stockrequest.KindPurchaseReceipt, stockrequest.ReasonProductNotFound, true},
		"receipt, inactive":       {stockrequest.KindPurchaseReceipt, stockrequest.ReasonProductInactive, true},
		"receipt, mismatch":       {stockrequest.KindPurchaseReceipt, stockrequest.ReasonBatchMismatch, true},
		"receipt, expired":        {stockrequest.KindPurchaseReceipt, stockrequest.ReasonBatchExpired, true},
		"receipt, invalid":        {stockrequest.KindPurchaseReceipt, stockrequest.ReasonInvalidBatch, true},
		"return, no batch":        {stockrequest.KindMakerReturn, stockrequest.ReasonBatchNotFound, true},
		"return, not quarantined": {stockrequest.KindMakerReturn, stockrequest.ReasonNotQuarantined, true},
		"no reason":               {stockrequest.KindMakerReturn, "", false},
		"outside the list":        {stockrequest.KindMakerReturn, "because", false},
		"another kind's reason":   {stockrequest.KindMakerReturn, stockrequest.ReasonBatchMismatch, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, err := stockrequest.NewRefused(id, tid, c.kind, "src", c.reason, []byte(`{}`), actor, at)
			if !c.ok {
				require.ErrorIs(t, err, stockrequest.ErrInvalid)
				return
			}
			require.NoError(t, err)
			require.Equal(t, stockrequest.OutcomeRefused, r.Outcome())
			require.Equal(t, c.reason, r.Reason())
		})
	}
}

func TestUnmarshalFromDB_DoesNotValidate(t *testing.T) {
	t.Parallel()
	r := stockrequest.UnmarshalFromDB(stockrequest.Snapshot{ID: "x", Kind: "legacy", Outcome: "refused", Reason: "gone"})
	require.Equal(t, stockrequest.Kind("legacy"), r.Kind())
	require.Equal(t, stockrequest.Reason("gone"), r.Reason())
	require.Equal(t, stockrequest.ID("x"), r.ID())
}

func TestNewDone_NeedsWhoItRanFor(t *testing.T) {
	t.Parallel()
	id, tid, _ := newIDs()
	_, err := stockrequest.NewDone(id, tid, stockrequest.KindMakerReturn, "n", []byte(`{}`), "", at)
	require.ErrorIs(t, err, stockrequest.ErrInvalid)
}

// Orders accepts exactly these reasons for a refused shipment (its dispatchrequest.Reason closed list).
// The strings are the wire contract: changing one breaks the dispatch saga.
func TestShipmentReasons_AreOrdersClosedList(t *testing.T) {
	t.Parallel()
	require.Equal(t, "order_stock_not_held", string(stockrequest.ReasonOrderStockNotHeld))
	require.Equal(t, "order_stock_mismatch", string(stockrequest.ReasonOrderStockMismatch))
	require.Equal(t, "order_stock_expired", string(stockrequest.ReasonOrderStockExpired))
	id, tid, who := newIDs()
	for _, r := range []stockrequest.Reason{stockrequest.ReasonOrderStockNotHeld, stockrequest.ReasonOrderStockMismatch, stockrequest.ReasonOrderStockExpired} {
		_, err := stockrequest.NewRefused(id, tid, stockrequest.KindOrderShipment, "n", r, []byte(`{}`), who, at)
		require.NoError(t, err, r)
	}
}

// Apply credit plan 2 T8: an order's reservation and its release are decided in the ledger too. A reservation done holds
// the order's stock; a reservation refused order_reopened was voided by the order's return to quotation before it ran. A
// release is always done (it drains what is still held, nothing when nothing is), so it has no refusal.
func TestOrderKinds_ReservationAndRelease(t *testing.T) {
	t.Parallel()
	id, tid, actor := newIDs()
	_, err := stockrequest.NewDone(id, tid, stockrequest.KindOrderReservation, "order-1", []byte(`{}`), actor, at)
	require.NoError(t, err)
	voided, err := stockrequest.NewRefused(id, tid, stockrequest.KindOrderReservation, "order-1", stockrequest.ReasonOrderReopened, []byte(`{}`), actor, at)
	require.NoError(t, err)
	require.Equal(t, stockrequest.ReasonOrderReopened, voided.Reason())
	_, err = stockrequest.NewDone(id, tid, stockrequest.KindOrderRelease, "order-1", []byte(`{"batch_count":1}`), actor, at)
	require.NoError(t, err)
	_, err = stockrequest.NewRefused(id, tid, stockrequest.KindOrderRelease, "order-1", stockrequest.ReasonOrderReopened, []byte(`{}`), actor, at)
	require.ErrorIs(t, err, stockrequest.ErrInvalid, "a release is never refused")
	_, err = stockrequest.NewRefused(id, tid, stockrequest.KindOrderShipment, "order-1", stockrequest.ReasonOrderReopened, []byte(`{}`), actor, at)
	require.ErrorIs(t, err, stockrequest.ErrInvalid, "order_reopened is the reservation's reason only")
}
