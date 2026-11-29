package command_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulktransfer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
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
	w.h = command.NewBulkReassignWorkItemsHandler(command.NewReassignWorkItemHandler(w.repo, mem, now), w.repo, uuid.NewString)
	return w
}

func (w *bulkWorld) cmd() command.BulkReassignWorkItemsCommand {
	return command.BulkReassignWorkItemsCommand{TenantID: w.tid, ToAssignee: w.to, ActedBy: w.lead, Reason: "leaver"} // nil MayAssignTo: the whole company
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
	cmd.MayAssignTo = mayAssign(w.lead, w.leaver, w.to)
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

// movingRepo is the fake repository where someone hands one task on by hand right after the bulk
// call selected it (the race of LVR-I10).
type movingRepo struct {
	*workitemtest.FakeRepository
	move  workitem.ID
	to    string
	moved bool
}

func (r *movingRepo) ListPage(ctx context.Context, tid tenant.ID, f workitem.ListFilter, c pagination.Cursor, n int) (pagination.Page[*workitem.WorkItem], error) {
	page, err := r.FakeRepository.ListPage(ctx, tid, f, c, n)
	if err == nil && !r.moved {
		r.moved = true
		err = r.FakeRepository.UpdateByID(ctx, tid, r.move, func(w *workitem.WorkItem) (bool, error) {
			return true, w.ReassignInBatchAs(r.to, r.to, "", "moved by hand", "", fixedNow)
		})
	}
	return page, err
}

// LVR-I10: "everything the member holds" moves what they still hold when its turn comes: a task
// someone handed on by hand since the selection keeps that decision (skipped as work_item_moved,
// the CRM twin's lead_moved), so a leaver's hand-over never undoes a manual reassignment.
func TestBulkReassign_ATaskMovedSinceTheSelectionKeepsItsNewHolder(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t, 2)
	repo := &movingRepo{FakeRepository: w.repo, move: w.open[0], to: w.lead}
	h := command.NewBulkReassignWorkItemsHandler(command.NewReassignWorkItemHandler(repo, newFakeMemberships(w.leaver, w.to, w.lead), func() time.Time { return fixedNow }), repo, uuid.NewString)
	cmd := w.cmd()
	cmd.FromAssignee = w.leaver
	out, err := h.Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Equal(t, w.lead, w.repo.ByID[w.open[0]].AssignedToMembershipID(), "the manual move stands")
	require.Equal(t, w.to, w.repo.ByID[w.open[1]].AssignedToMembershipID())
	require.Equal(t, 1, out.Assigned)
	require.Equal(t, []command.BulkSkip{{ID: w.open[0], Code: command.SkipCodeWorkItemMoved}}, out.Skipped)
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
