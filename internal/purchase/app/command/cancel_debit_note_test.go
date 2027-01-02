package command_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/stretchr/testify/require"
)

// P1: cancelling an issued note puts back what it took off its bill.
func TestCancelDebitNote_RestoresTheBill(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	id, b := w.returnedNote()
	require.NoError(t, command.NewIssueDebitNoteOnReturnHandler(w.uow, w.money, w.notes, clock).
		Handle(t.Context(), command.IssueDebitNoteOnReturnCommand{TenantID: w.tenantID, NoteID: id}))
	h := command.NewCancelDebitNoteHandler(w.uow, w.money, w.notes, w.bills, clock)
	cancel := command.CancelDebitNoteCommand{TenantID: w.tenantID, Actor: w.actor, NoteID: id, Reason: "wrong batch"}

	require.NoError(t, h.Handle(t.Context(), cancel))
	require.Equal(t, debitnote.StatusCancelled, w.notes.Notes[id].Status())
	require.EqualValues(t, 210000, w.bills.Bills[b].Outstanding())

	require.ErrorIs(t, h.Handle(t.Context(), cancel), debitnote.ErrCancelled)
	require.EqualValues(t, 210000, w.bills.Bills[b].Outstanding())
}
