package subscribers_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	inventoryevents "github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote/creditnotetest"
	"github.com/leadkart/leadkart-go/internal/orders/ports/subscribers"
)

// A refusal is kept on the note whose goods Inventory would not take out, for the attempt it answers.
func TestCreditNoteReversalSubscriber_KeepsTheRefusal(t *testing.T) {
	t.Parallel()
	tid, noteID, requestID, at := uuid.New(), uuid.New(), uuid.New(), time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	n := creditnote.UnmarshalFromDB(creditnote.Snapshot{
		ID: creditnote.ID(noteID.String()), TenantID: tenancy.ID(tid.String()), Restock: creditnote.RestockFromDB(at, at, creditnote.Reversal{}),
	})
	require.NoError(t, n.Restock().RequestReversal(creditnote.Reversal{
		RequestID: requestID.String(), RequestedBy: memberid.ID(uuid.NewString()), Reason: "wrong", RequestedAt: at,
	}))
	notes := creditnotetest.NewFakeRepository()
	require.NoError(t, notes.Add(t.Context(), n))
	s := subscribers.NewCreditNoteReversalSubscriber(command.FinishCreditNoteReversalHandler{}, command.NewRefuseCreditNoteReversalHandler(notes))

	require.NoError(t, s.HandleRefused(t.Context(), &inventoryevents.CustomerReturnReversalRefusedV1{
		TenantIDClaim: tid, CreditNoteID: noteID, RequestID: requestID, Reason: "stock_moved",
	}))

	require.Equal(t, "stock_moved", n.Restock().Reversal().Refusal)
	require.Len(t, subscribers.CreditNoteReversalHandlers(s), 2)
	require.Empty(t, subscribers.CreditNoteReversalHandlers(nil))
}
