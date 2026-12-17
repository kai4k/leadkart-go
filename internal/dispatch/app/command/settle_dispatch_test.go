package command_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote/consignmentnotetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// dispatchingNote seeds a note with an attempt running and returns its attempt id.
func dispatchingNote(t *testing.T, repo *consignmentnotetest.FakeRepository) (tenant.ID, consignmentnote.ID, string) {
	t.Helper()
	tID, cnID, actor := seedPending(t, repo)
	require.NoError(t, newRequestHandler(repo, &fakeAddress{facts: addressed}, fixedNow).Handle(t.Context(), requestCmd(tID, cnID, actor)))
	got, err := repo.GetByID(t.Context(), tID, cnID)
	require.NoError(t, err)
	return tID, cnID, got.DispatchAttemptID()
}

func TestCompleteDispatch_SettlesTheNoteOnceAndIgnoresAnotherAttempt(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, cnID, attempt := dispatchingNote(t, repo)
	h := command.NewCompleteDispatchHandler(repo, fixedNow)
	repo.DrainedEvents = nil

	require.NoError(t, h.Handle(t.Context(), command.CompleteDispatchCommand{TenantID: tID, ConsignmentNoteID: cnID, AttemptID: ids.NewV7().String()}))
	requireStatus(t, repo, tID, cnID, consignmentnote.StatusDispatching)
	require.Empty(t, repo.DrainedEvents)

	require.NoError(t, h.Handle(t.Context(), command.CompleteDispatchCommand{TenantID: tID, ConsignmentNoteID: cnID, AttemptID: attempt}))
	require.NoError(t, h.Handle(t.Context(), command.CompleteDispatchCommand{TenantID: tID, ConsignmentNoteID: cnID, AttemptID: attempt}))

	requireStatus(t, repo, tID, cnID, consignmentnote.StatusDispatched)
	require.Len(t, repo.DrainedEvents, 1, "a repeated answer records nothing")
}

func TestFailDispatch_SettlesTheNoteWithTheCode(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, cnID, attempt := dispatchingNote(t, repo)
	h := command.NewFailDispatchHandler(fakeUoW{}, repo, &consignmentnotetest.FakeOrderNotesLocker{}, consignmentnotetest.NewFakeReopenRepository(), fixedNow)

	cmd := command.FailDispatchCommand{TenantID: tID, ConsignmentNoteID: cnID, AttemptID: attempt, Code: consignmentnote.FailureOrderStockExpired}
	require.NoError(t, h.Handle(t.Context(), cmd))
	require.NoError(t, h.Handle(t.Context(), cmd))

	got, err := repo.GetByID(t.Context(), tID, cnID)
	require.NoError(t, err)
	require.Equal(t, consignmentnote.StatusDispatchFailed, got.Status())
	require.Equal(t, consignmentnote.FailureOrderStockExpired, got.DispatchFailureCode())
}

func TestFailDispatch_ACodeOutsideTheListIsRefused(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, cnID, attempt := dispatchingNote(t, repo)
	err := command.NewFailDispatchHandler(fakeUoW{}, repo, &consignmentnotetest.FakeOrderNotesLocker{}, consignmentnotetest.NewFakeReopenRepository(), fixedNow).Handle(t.Context(),
		command.FailDispatchCommand{TenantID: tID, ConsignmentNoteID: cnID, AttemptID: attempt, Code: "made_up"})
	require.ErrorIs(t, err, consignmentnote.ErrInvalid)
	requireStatus(t, repo, tID, cnID, consignmentnote.StatusDispatching)
}

func TestCancelForOrder_FailsADispatchingNote(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, cnID, attempt := dispatchingNote(t, repo)
	actor := ids.NewV7().String()

	note, err := repo.GetByID(t.Context(), tID, cnID)
	require.NoError(t, err)
	out, err := command.NewCancelForOrderHandler(fakeUoW{}, repo, &consignmentnotetest.FakeOrderNotesLocker{}, consignmentnotetest.NewFakeCancellationRepository(), fixedNow).
		Handle(t.Context(), command.CancelForOrderCommand{TenantID: tID, OrderID: note.OrderID(), Reason: "customer left", CancelledBy: membershipOf(actor), NoteExpected: true})
	require.NoError(t, err)
	require.Equal(t, cnID, out.ConsignmentNoteID)

	got, _ := repo.GetByID(t.Context(), tID, cnID)
	require.Equal(t, consignmentnote.StatusFailed, got.Status())
	require.Equal(t, "order cancelled: customer left", got.FailureReason())
	require.NoError(t, command.NewCompleteDispatchHandler(repo, fixedNow).Handle(t.Context(),
		command.CompleteDispatchCommand{TenantID: tID, ConsignmentNoteID: cnID, AttemptID: attempt}))
	requireStatus(t, repo, tID, cnID, consignmentnote.StatusFailed)
}
