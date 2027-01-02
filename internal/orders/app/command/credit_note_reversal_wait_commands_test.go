package command_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote/creditnotetest"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// waitingReversal stores a restocked note whose reversal Inventory has not answered.
func waitingReversal(t *testing.T) (*creditnotetest.FakeRepository, *creditnote.CreditNote, command.ReversalWaitCommand) {
	t.Helper()
	notes, _, n, _ := restockNote(t)
	require.True(t, n.Restock().MarkRestocked(now()))
	require.NoError(t, n.Restock().RequestReversal(creditnote.Reversal{
		RequestID: uuid.NewString(), RequestedBy: memberid.ID(uuid.NewString()), Reason: "wrong note", RequestedAt: now(),
	}))
	return notes, n, command.ReversalWaitCommand{TenantID: n.TenantID(), CreditNoteID: n.ID(), By: memberid.ID(uuid.NewString())}
}

// try-again: reversal
func TestResendCreditNoteReversal_AsksAgainUnderTheSameAttempt(t *testing.T) {
	t.Parallel()
	notes, n, cmd := waitingReversal(t)
	events := &fakeEnqueuer{}
	later := now().Add(time.Hour)
	h := command.NewResendCreditNoteReversalHandler(fakeUoW{}, notes, notes, events, func() time.Time { return later })
	asked := n.Restock().Reversal()

	require.NoError(t, h.Handle(t.Context(), cmd))

	require.Equal(t, later, n.Restock().Reversal().RequestedAt)
	require.Len(t, events.events, 1)
	again, ok := events.events[0].(integrationevents.SalesReturnReversalRequestedV1)
	require.True(t, ok)
	require.Equal(t, asked.RequestID, again.RequestID)
	require.Equal(t, asked.RequestedBy.String(), again.RequestedByMembershipID)
	require.Len(t, again.Lines, 1)

	require.True(t, n.Restock().FinishReversal(asked.RequestID))
	require.ErrorIs(t, h.Handle(t.Context(), cmd), command.ErrNothingPending)
	require.Len(t, events.events, 1)
}

func TestAbandonCreditNoteReversal_TellsInventoryAndWaitsForItsAnswer(t *testing.T) {
	t.Parallel()
	notes, n, cmd := waitingReversal(t)
	events := &fakeEnqueuer{}
	h := command.NewAbandonCreditNoteReversalHandler(fakeUoW{}, notes, notes, events, now)
	asked := n.Restock().Reversal()

	require.NoError(t, h.Handle(t.Context(), cmd))

	require.Equal(t, asked, n.Restock().Reversal(), "only Inventory's answer ends the wait")
	require.Len(t, events.events, 1)
	gone, ok := events.events[0].(integrationevents.SalesReturnReversalAbandonedV1)
	require.True(t, ok)
	require.Equal(t, asked.RequestID, gone.RequestID)
	require.Equal(t, n.ID().String(), gone.CreditNoteID)
	require.Equal(t, cmd.By.String(), gone.AbandonedByMembershipID)

	require.True(t, n.Restock().RefuseReversal(asked.RequestID, "abandoned"))
	require.ErrorIs(t, h.Handle(t.Context(), cmd), command.ErrNothingPending)
	require.Len(t, events.events, 1)
}
