package consignmentnote_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
)

func TestNote_AmendShipment_CorrectsCarrierAndDocketOfSentGoods(t *testing.T) {
	t.Parallel()
	for _, status := range []consignmentnote.Status{consignmentnote.StatusDispatched, consignmentnote.StatusInTransit, consignmentnote.StatusDelivered, consignmentnote.StatusFailed} {
		cn, _ := noteIn(t, status)
		cn.PullEvents()

		changed, err := cn.AmendShipment(" DTDC ", " D-2 ", " typed wrong ")

		require.NoError(t, err, status)
		require.True(t, changed)
		require.Equal(t, "DTDC", cn.CarrierName())
		require.Equal(t, "D-2", cn.DocketNumber())
		require.Equal(t, "typed wrong", cn.CorrectionReason())
		require.Equal(t, status, cn.Status())
		require.Empty(t, cn.PullEvents())
		changed, err = cn.AmendShipment("DTDC", "D-2", "again")
		require.NoError(t, err)
		require.False(t, changed, "the same values change nothing")
	}
}

func TestNote_AmendShipment_Refusals(t *testing.T) {
	t.Parallel()
	sent, _ := noteIn(t, consignmentnote.StatusDispatched)
	for name, in := range map[string][3]string{
		"no carrier": {"", "D-2", "r"}, "long carrier": {strings.Repeat("c", 201), "D-2", "r"},
		"no docket": {"DTDC", " ", "r"}, "no reason": {"DTDC", "D-2", " "},
		"long reason": {"DTDC", "D-2", strings.Repeat("r", consignmentnote.MaxFailureReasonChars+1)},
	} {
		_, err := sent.AmendShipment(in[0], in[1], in[2])
		require.ErrorIs(t, err, consignmentnote.ErrInvalid, name)
	}
	_, err := sent.AmendShipment("DTDC", "D-2", strings.Repeat("r", consignmentnote.MaxFailureReasonChars+1))
	require.ErrorIs(t, err, textlimit.ErrTooLong)
	_, err = pendingNote(t).AmendShipment("DTDC", "D-2", "r")
	require.ErrorIs(t, err, consignmentnote.ErrInvalidTransition)
}

func TestNote_CorrectStatus_TakesBackTheLastStatus(t *testing.T) {
	t.Parallel()
	cn, _ := noteIn(t, consignmentnote.StatusInTransit)
	require.NoError(t, cn.MarkDelivered(newActor(), fixedNow()))
	cn.PullEvents()

	require.NoError(t, cn.CorrectStatus(consignmentnote.StatusDelivered, "marked the wrong note", newActor(), fixedNow()))
	require.Equal(t, consignmentnote.StatusInTransit, cn.Status())
	require.Nil(t, cn.DeliveredAt())
	require.Equal(t, "marked the wrong note", cn.CorrectionReason())
	events := cn.PullEvents()
	require.Len(t, events, 1)
	require.IsType(t, consignmentnote.DeliveryCorrectedEvent{}, events[0])

	require.NoError(t, cn.CorrectStatus(consignmentnote.StatusInTransit, "no scan yet", newActor(), fixedNow()))
	require.Equal(t, consignmentnote.StatusDispatched, cn.Status())
	require.Nil(t, cn.InTransitAt())
	require.Empty(t, cn.PullEvents(), "only a taken back delivery concerns the order")

	require.NoError(t, cn.MarkFailed("not home", newActor(), fixedNow()))
	require.NoError(t, cn.CorrectStatus(consignmentnote.StatusFailed, "it was delivered", newActor(), fixedNow()))
	require.Equal(t, consignmentnote.StatusDispatched, cn.Status())
	require.Nil(t, cn.FailedAt())
	require.Empty(t, cn.FailureReason())
}

func TestNote_CorrectStatus_Refusals(t *testing.T) {
	t.Parallel()
	sent, _ := noteIn(t, consignmentnote.StatusDispatched)
	require.ErrorIs(t, sent.CorrectStatus(consignmentnote.StatusDispatched, "r", newActor(), fixedNow()), consignmentnote.ErrInvalidTransition, "a dispatch is not taken back")
	require.ErrorIs(t, sent.CorrectStatus(consignmentnote.StatusDelivered, "r", newActor(), fixedNow()), consignmentnote.ErrInvalidTransition, "the note moved since it was read")
	moving, _ := noteIn(t, consignmentnote.StatusInTransit)
	require.ErrorIs(t, moving.CorrectStatus(consignmentnote.StatusInTransit, " ", newActor(), fixedNow()), consignmentnote.ErrInvalid)
	never := pendingNote(t)
	require.NoError(t, never.CancelForOrder("customer", newActor(), fixedNow()))
	require.ErrorIs(t, never.CorrectStatus(consignmentnote.StatusFailed, "r", newActor(), fixedNow()), consignmentnote.ErrInvalidTransition, "goods that never left")
}
