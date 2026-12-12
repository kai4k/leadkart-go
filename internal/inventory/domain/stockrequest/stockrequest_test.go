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
