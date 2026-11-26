package command_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulktransfer"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem/workitemtest"
)

// ADR 0076 L6 for Tasks: the team lead moves a leaver's open tasks to one active member in one call,
// by ids or by "everything this member holds". Same pattern as the CRM bulk transfer
// (common/bulktransfer): per-record skips, a shared batch id, a count of what is left.

type bulkWorld struct {
	tid              tenant.ID
	leaver, to, lead string
	repo             *workitemtest.FakeRepository
	h                command.BulkReassignWorkItemsHandler
	open             []workitem.ID
	done, otherHolds workitem.ID
}

func newBulkWorld(t *testing.T, nOpen int) *bulkWorld {
	t.Helper()
	w := &bulkWorld{tid: tenant.ID(uuid.NewString()), leaver: uuid.NewString(), to: uuid.NewString(), lead: uuid.NewString(), repo: workitemtest.NewFakeRepository()}
	now := func() time.Time { return fixedNow }
	add := func(holder string, finish bool) workitem.ID {
		id := workitem.ID(uuid.NewString())
		wi, err := workitem.NewManual(workitem.NewParams{
			ID: id, TenantID: w.tid, Type: workitem.TypeFollowUp, Title: "Call",
			AssignedToMembershipID: holder, AssignedByMembershipID: w.lead, CreatedByMembershipID: w.lead,
			DueAt: fixedNow.Add(time.Hour), Now: fixedNow,
		})
		require.NoError(t, err)
		if finish {
			require.NoError(t, wi.Start(holder, fixedNow))
			require.NoError(t, wi.Complete(holder, fixedNow))
		}
		require.NoError(t, w.repo.Add(t.Context(), wi))
		return id
	}
	for range nOpen {
		w.open = append(w.open, add(w.leaver, false))
	}
	w.done = add(w.leaver, true)
	w.otherHolds = add(w.lead, false)
	mem := newFakeMemberships(w.leaver, w.to, w.lead)
	hier := &fakeHierarchy{Subordinates: map[string][]string{w.lead: {w.lead, w.leaver, w.to}}}
	w.h = command.NewBulkReassignWorkItemsHandler(command.NewReassignWorkItemHandler(w.repo, hier, mem, now), w.repo, uuid.NewString)
	return w
}

func (w *bulkWorld) cmd() command.BulkReassignWorkItemsCommand {
	return command.BulkReassignWorkItemsCommand{TenantID: w.tid, ToAssignee: w.to, ActedBy: w.lead, Reason: "leaver", AnyActiveMember: true}
}

func TestBulkReassign_EverythingTheSourceMemberHolds(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t, 3)
	cmd := w.cmd()
	cmd.FromAssignee = w.leaver
	out, err := w.h.Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Equal(t, 3, out.Assigned)
	require.Empty(t, out.Skipped)
	require.Zero(t, out.Remaining)
	require.NotEmpty(t, out.BatchID)
	for _, id := range w.open {
		require.Equal(t, w.to, w.repo.ByID[id].AssignedToMembershipID())
	}
	require.Equal(t, w.leaver, w.repo.ByID[w.done].AssignedToMembershipID(), "a finished task is history")
	require.Equal(t, w.lead, w.repo.ByID[w.otherHolds].AssignedToMembershipID())
}

func TestBulkReassign_ByIDsSkipsWhatTheCallerCannotSeeAndWhatIsFinished(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t, 1)
	cmd := w.cmd()
	cmd.AnyActiveMember = false
	cmd.OnlyVisibleTo = &command.Visibility{Members: []string{w.leaver}}
	cmd.WorkItemIDs = []workitem.ID{w.open[0], w.otherHolds, w.done}
	out, err := w.h.Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Equal(t, 1, out.Assigned)
	require.ElementsMatch(t, []command.BulkSkip{
		{ID: w.otherHolds, Code: command.SkipCodeWorkItemNotFound},
		{ID: w.done, Code: command.SkipCodeWorkItemTerminal},
	}, out.Skipped)
}

// I-5: a task the target already holds counts as assigned (the CRM bulk call's rule), so a
// repeated call reports the same number; M-1 for Tasks: a repeated id counts once.
func TestBulkReassign_AlreadyWithTheTargetCountsAndRepeatedIDsOnce(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t, 2)
	cmd := w.cmd()
	cmd.WorkItemIDs = []workitem.ID{w.open[0], w.open[1], w.open[0]}
	out, err := w.h.Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Equal(t, 2, out.Assigned)
	again, err := w.h.Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Equal(t, 2, again.Assigned, "the repeat finds both tasks already with the target")
	require.Empty(t, again.Skipped)
}

func TestBulkReassign_TargetAndSelectionRules(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t, 1)

	bad := w.cmd()
	bad.FromAssignee = w.leaver
	bad.ToAssignee = uuid.NewString() // not a member
	_, err := w.h.Handle(t.Context(), bad)
	require.ErrorIs(t, err, command.ErrInvalidAssignee)
	require.Equal(t, w.leaver, w.repo.ByID[w.open[0]].AssignedToMembershipID(), "an ineligible target moves nothing")

	both := w.cmd()
	both.FromAssignee = w.leaver
	both.WorkItemIDs = w.open
	_, err = w.h.Handle(t.Context(), both)
	require.ErrorIs(t, err, bulktransfer.ErrSelection)

	neither := w.cmd()
	_, err = w.h.Handle(t.Context(), neither)
	require.ErrorIs(t, err, bulktransfer.ErrSelection)
}

func TestBulkReassign_LimitLeavesTheRestForTheNextCall(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t, 5)
	cmd := w.cmd()
	cmd.FromAssignee = w.leaver
	cmd.Limit = 2
	out, err := w.h.Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Equal(t, 2, out.Assigned)
	require.Equal(t, 3, out.Remaining)
}
