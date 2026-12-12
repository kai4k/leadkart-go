package command_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote/consignmentnotetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// seedPending writes a pending ConsignmentNote into the fake repo
// + returns (tenantID, cnID, actor) for the test to drive transitions.
func seedPending(t *testing.T, repo *consignmentnotetest.FakeRepository) (tenant.ID, consignmentnote.ID, membership.ID) {
	t.Helper()
	tID := tenant.ID(ids.NewV7().String())
	actor := membership.ID(ids.NewV7().String())
	cn, err := consignmentnote.New(consignmentnote.NewInput{
		ID:                    consignmentnote.ID(ids.NewV7().String()),
		TenantID:              tID,
		OrderID:               consignmentnote.OrderID(ids.NewV7().String()),
		CustomerLeadID:        consignmentnote.LeadID(ids.NewV7().String()),
		CarrierName:           "BlueDart",
		BoxCount:              3,
		WeightGrams:           7500,
		CreatedByMembershipID: actor,
		Now:                   fixedNow(),
	})
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), cn))
	return tID, cn.ID(), actor
}

// sendOff takes a pending note through a whole successful attempt (the request, then the answer of Orders).
func sendOff(t *testing.T, repo *consignmentnotetest.FakeRepository, tID tenant.ID, cnID consignmentnote.ID, actor membership.ID, docket string) {
	t.Helper()
	cmd := requestCmd(tID, cnID, actor)
	cmd.DocketNumber = docket
	require.NoError(t, newRequestHandler(repo, &fakeAddress{facts: addressed}, fixedNow).Handle(t.Context(), cmd))
	got, err := repo.GetByID(t.Context(), tID, cnID)
	require.NoError(t, err)
	require.NoError(t, command.NewCompleteDispatchHandler(repo, fixedNow).Handle(t.Context(),
		command.CompleteDispatchCommand{TenantID: tID, ConsignmentNoteID: cnID, AttemptID: got.DispatchAttemptID()}))
}

// ----- MarkInTransitHandler -----

func TestMarkInTransitHandler_HappyPath(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, cnID, actor := seedPending(t, repo)
	transitH := command.NewMarkInTransitHandler(repo, fixedNow)

	// Walk pending → dispatched → in_transit.
	sendOff(t, repo, tID, cnID, actor, "BDX-1")
	require.NoError(t, transitH.Handle(t.Context(), command.MarkInTransitCommand{
		TenantID: tID, ConsignmentNoteID: cnID, TransitionedByMembership: actor,
	}))

	got, _ := repo.GetByID(t.Context(), tID, cnID)
	if got.Status() != consignmentnote.StatusInTransit {
		t.Errorf("status=%s want in_transit", got.Status())
	}
}

func TestMarkInTransitHandler_RejectsFromPending(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, cnID, actor := seedPending(t, repo)
	h := command.NewMarkInTransitHandler(repo, fixedNow)

	// pending → in_transit is NOT a permitted forward edge.
	err := h.Handle(t.Context(), command.MarkInTransitCommand{
		TenantID: tID, ConsignmentNoteID: cnID, TransitionedByMembership: actor,
	})
	if !errors.Is(err, consignmentnote.ErrInvalidTransition) {
		t.Errorf("got %v want consignmentnote.ErrInvalidTransition", err)
	}
}

// ----- MarkDeliveredHandler -----

func TestMarkDeliveredHandler_FromDispatched(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, cnID, actor := seedPending(t, repo)
	deliverH := command.NewMarkDeliveredHandler(repo, fixedNow)

	sendOff(t, repo, tID, cnID, actor, "BDX-9")
	// Some carriers skip in_transit + go straight to delivered.
	require.NoError(t, deliverH.Handle(t.Context(), command.MarkDeliveredCommand{
		TenantID: tID, ConsignmentNoteID: cnID, TransitionedByMembership: actor,
	}))

	got, _ := repo.GetByID(t.Context(), tID, cnID)
	if got.Status() != consignmentnote.StatusDelivered {
		t.Errorf("status=%s want delivered", got.Status())
	}
}

// ----- MarkFailedHandler -----

func TestMarkFailedHandler_FromAnyNonTerminal(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, cnID, actor := seedPending(t, repo)
	h := command.NewMarkFailedHandler(repo, fixedNow)

	require.NoError(t, h.Handle(t.Context(), command.MarkFailedCommand{
		TenantID: tID, ConsignmentNoteID: cnID,
		Reason: "address not found", TransitionedByMembership: actor,
	}))

	got, _ := repo.GetByID(t.Context(), tID, cnID)
	if got.Status() != consignmentnote.StatusFailed {
		t.Errorf("status=%s want failed", got.Status())
	}
	if got.FailureReason() != "address not found" {
		t.Errorf("reason=%q", got.FailureReason())
	}
}

func TestMarkFailedHandler_RejectsEmptyReason(t *testing.T) {
	t.Parallel()
	repo := consignmentnotetest.NewFakeRepository()
	tID, cnID, actor := seedPending(t, repo)
	h := command.NewMarkFailedHandler(repo, fixedNow)

	err := h.Handle(t.Context(), command.MarkFailedCommand{
		TenantID: tID, ConsignmentNoteID: cnID,
		Reason: "  ", TransitionedByMembership: actor,
	})
	if !errors.Is(err, consignmentnote.ErrInvalid) {
		t.Errorf("got %v want wrapping consignmentnote.ErrInvalid", err)
	}
}
