package command_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote/consignmentnotetest"
)

func addPending(t *testing.T, repo *consignmentnotetest.FakeRepository, tID tenancy.ID, actor memberid.ID) consignmentnote.ID {
	t.Helper()
	cn, err := consignmentnote.New(consignmentnote.NewInput{
		ID:                    consignmentnote.ID(ids.NewV7().String()),
		TenantID:              tID,
		OrderID:               consignmentnote.OrderID(ids.NewV7().String()),
		CustomerLeadID:        consignmentnote.LeadID(ids.NewV7().String()),
		CarrierName:           "BlueDart",
		BoxCount:              1,
		WeightGrams:           500,
		CreatedByMembershipID: actor,
		Now:                   fixedNow(),
	})
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), cn))
	return cn.ID()
}

func newBulkHandler(repo consignmentnote.Repository, address command.CustomerAddressReader) command.BulkDispatchHandler {
	return command.NewBulkDispatchHandler(newRequestHandler(repo, address, fixedNow))
}

func TestBulkDispatch_SkipsNotPacked(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, first, actor := seedPending(t, repo)
	failed := addPending(t, repo, tID, actor)
	last := addPending(t, repo, tID, actor)
	require.NoError(t, repo.UpdateByID(t.Context(), tID, failed, func(cn *consignmentnote.ConsignmentNote) (bool, error) {
		return true, cn.CancelForOrder("cancelled by the customer", actor, fixedNow())
	}))
	unknown := consignmentnote.ID(ids.NewV7().String())
	repo.DrainedEvents = nil

	got, err := newBulkHandler(repo, &fakeAddress{facts: addressed}).Handle(t.Context(), command.BulkDispatchCommand{
		TenantID: tID, RequestedBy: actor,
		Notes: []command.BulkDispatchNote{
			{ConsignmentNoteID: first, DocketNumber: "BDX-1"},
			{ConsignmentNoteID: failed, DocketNumber: "BDX-2"},
			{ConsignmentNoteID: unknown, DocketNumber: "BDX-3"},
			{ConsignmentNoteID: last, DocketNumber: " "},
		},
	})

	require.NoError(t, err)
	require.Equal(t, 1, got.Dispatched)
	require.Len(t, got.Skipped, 3)
	require.Equal(t, failed, got.Skipped[0].ID)
	require.ErrorIs(t, got.Skipped[0].Reason, consignmentnote.ErrInvalidTransition)
	require.Equal(t, unknown, got.Skipped[1].ID)
	require.ErrorIs(t, got.Skipped[1].Reason, consignmentnote.ErrNotFound)
	require.Equal(t, last, got.Skipped[2].ID)
	require.ErrorIs(t, got.Skipped[2].Reason, consignmentnote.ErrInvalid)
	requireStatus(t, repo, tID, first, consignmentnote.StatusDispatching)
	requireStatus(t, repo, tID, last, consignmentnote.StatusPending)
	require.Len(t, requestedEvents(repo), 1, "each dispatched note asks once, a skipped one not at all")
}

func TestBulkDispatch_SkipsACustomerWithoutAnAddress(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, cnID, actor := seedPending(t, repo)

	got, err := newBulkHandler(repo, &fakeAddress{facts: command.AddressFacts{Name: "City Medicos"}}).Handle(t.Context(),
		command.BulkDispatchCommand{TenantID: tID, RequestedBy: actor, Notes: []command.BulkDispatchNote{{ConsignmentNoteID: cnID, DocketNumber: "BDX-1"}}})

	require.NoError(t, err)
	require.Zero(t, got.Dispatched)
	require.Len(t, got.Skipped, 1)
	var missing *completeness.MissingError
	require.ErrorAs(t, got.Skipped[0].Reason, &missing)
}

// A failure of one note (here CRM answering an error for its customer) skips that note and the rest are still asked:
// the notes already dispatched are never hidden behind a failed call.
func TestBulkDispatch_AnUnexpectedFailureSkipsThatNoteAndGoesOn(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, first, actor := seedPending(t, repo)
	second := addPending(t, repo, tID, actor)
	boom := errors.New("crm is down")

	got, err := newBulkHandler(repo, &fakeAddress{err: boom}).Handle(t.Context(), command.BulkDispatchCommand{
		TenantID: tID, RequestedBy: actor,
		Notes: []command.BulkDispatchNote{{ConsignmentNoteID: first, DocketNumber: "BDX-1"}, {ConsignmentNoteID: second, DocketNumber: "BDX-2"}},
	})

	require.NoError(t, err)
	require.Zero(t, got.Dispatched)
	require.Len(t, got.Skipped, 2)
	require.ErrorIs(t, got.Skipped[0].Reason, boom)
	require.ErrorIs(t, got.Skipped[1].Reason, boom)
}

func TestBulkDispatch_RefusesMoreThanAHundred(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	_, err := newBulkHandler(repo, &fakeAddress{}).Handle(t.Context(),
		command.BulkDispatchCommand{Notes: make([]command.BulkDispatchNote, command.MaxBulkDispatch+1)})
	require.ErrorIs(t, err, consignmentnote.ErrInvalid)
}

// failsNote fails the write of one note.
type failsNote struct {
	consignmentnote.Repository
	id consignmentnote.ID
}

func (f failsNote) UpdateByID(ctx context.Context, t tenancy.ID, id consignmentnote.ID, fn func(*consignmentnote.ConsignmentNote) (bool, error)) error {
	if id == f.id {
		return errors.New("database away")
	}
	return f.Repository.UpdateByID(ctx, t, id, fn)
}

// A bulk dispatch is one transaction a note and takes no command claim: a call that did only part of its notes is sent again,
// the note already asked is not asked twice and the rest are.
func TestBulkDispatch_ResendFinishesTheRestAndAsksNothingTwice(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, first, actor := seedPending(t, repo)
	second := addPending(t, repo, tID, actor)
	repo.DrainedEvents = nil
	cmd := command.BulkDispatchCommand{TenantID: tID, RequestedBy: actor,
		Notes: []command.BulkDispatchNote{{ConsignmentNoteID: first, DocketNumber: "BDX-1"}, {ConsignmentNoteID: second, DocketNumber: "BDX-2"}}}

	got, err := newBulkHandler(failsNote{repo, second}, &fakeAddress{facts: addressed}).Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Equal(t, 1, got.Dispatched)

	got, err = newBulkHandler(repo, &fakeAddress{facts: addressed}).Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Equal(t, 2, got.Dispatched)
	require.Empty(t, got.Skipped)
	require.Len(t, requestedEvents(repo), 2, "each note asks the carrier once")
}
