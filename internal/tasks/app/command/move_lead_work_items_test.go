package command_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem/workitemtest"
)

// ADR 0076 W7 (second half): when a lead is reassigned, the lead's OPEN tasks held by the previous
// assignee move to the new one. Tasks of other leads, of other holders, and finished tasks stay put.

func TestMoveLeadWorkItems_OpenTasksOfTheLeadFollowIt(t *testing.T) {
	t.Parallel()
	now := func() time.Time { return fixedNow }
	tid := tenant.ID(uuid.NewString())
	from, to, by, other := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	lead, otherLead := uuid.NewString(), uuid.NewString()
	repo := workitemtest.NewFakeRepository()
	add := func(assignee, leadID string, mutate func(*workitem.WorkItem)) workitem.ID {
		id := workitem.ID(uuid.NewString())
		w, err := workitem.NewAutoCreated(workitem.AutoCreateParams{
			ID: id, TenantID: tid, Type: workitem.TypeCallbackReminder, Title: "Callback",
			AssignedToMembershipID: assignee, AssignedByMembershipID: assignee, CreatedByMembershipID: assignee,
			DueAt: fixedNow.Add(time.Hour), Now: fixedNow, LeadID: leadID,
			Source: workitem.Source{Module: "crm", EntityType: "call_log", EntityID: uuid.NewString()},
		})
		require.NoError(t, err)
		if mutate != nil {
			mutate(w)
		}
		require.NoError(t, repo.Add(t.Context(), w))
		return id
	}
	pending := add(from, lead, nil)
	started := add(from, lead, func(w *workitem.WorkItem) { require.NoError(t, w.Start(from, fixedNow)) })
	done := add(from, lead, func(w *workitem.WorkItem) {
		require.NoError(t, w.Start(from, fixedNow))
		require.NoError(t, w.Complete(from, fixedNow))
	})
	elsewhere := add(from, otherLead, nil)
	someoneElses := add(other, lead, nil)

	owner := workitemtest.NewFakeLeadOwnership()
	out, err := command.NewMoveLeadWorkItemsHandler(repo, owner, now).Handle(t.Context(), command.MoveLeadWorkItemsCommand{
		TenantID: tid, LeadID: lead, From: from, To: to, By: by, Reason: "leaver", Version: 1,
	})
	require.NoError(t, err)
	require.Equal(t, 2, out.Moved)
	require.Equal(t, to, repo.ByID[pending].AssignedToMembershipID())
	require.Equal(t, to, repo.ByID[started].AssignedToMembershipID())
	require.Equal(t, from, repo.ByID[done].AssignedToMembershipID(), "a finished task is history")
	require.Equal(t, from, repo.ByID[elsewhere].AssignedToMembershipID(), "another lead's task stays")
	require.Equal(t, other, repo.ByID[someoneElses].AssignedToMembershipID(), "another holder's task stays")

	// replay: nothing left to move
	again, err := command.NewMoveLeadWorkItemsHandler(repo, owner, now).Handle(t.Context(), command.MoveLeadWorkItemsCommand{
		TenantID: tid, LeadID: lead, From: from, To: to, By: by, Reason: "leaver", Version: 1,
	})
	require.NoError(t, err)
	require.Zero(t, again.Moved)
}

// Review G4 scope I-2: the rep who logged the call is both assignee and assigner of the callback
// task. When the lead moves away, the old rep loses the task (404 on start and cancel); the one who
// moved it keeps it.
func TestMoveLeadWorkItems_TheOldRepLosesTheTaskWithTheLead(t *testing.T) {
	t.Parallel()
	now := func() time.Time { return fixedNow }
	tid := tenant.ID(uuid.NewString())
	oldRep, newRep, mover := uuid.NewString(), uuid.NewString(), uuid.NewString()
	lead := uuid.NewString()
	repo := workitemtest.NewFakeRepository()
	id := workitem.ID(uuid.NewString())
	w, err := workitem.NewAutoCreated(workitem.AutoCreateParams{
		ID: id, TenantID: tid, Type: workitem.TypeCallbackReminder, Title: "Callback",
		AssignedToMembershipID: oldRep, AssignedByMembershipID: oldRep, CreatedByMembershipID: oldRep,
		DueAt: fixedNow.Add(time.Hour), Now: fixedNow, LeadID: lead,
		Source: workitem.Source{Module: "crm", EntityType: "call_log", EntityID: uuid.NewString()},
	})
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), w))

	_, err = command.NewMoveLeadWorkItemsHandler(repo, workitemtest.NewFakeLeadOwnership(), now).Handle(t.Context(), command.MoveLeadWorkItemsCommand{
		TenantID: tid, LeadID: lead, From: oldRep, To: newRep, By: mover, Reason: "reassigned", Version: 1,
	})
	require.NoError(t, err)
	require.Equal(t, mover, repo.ByID[id].AssignedByMembershipID())

	asOldRep := &command.Visibility{Members: []string{oldRep}, AssignedBy: oldRep}
	require.ErrorIs(t, command.NewStartWorkItemHandler(repo, now).Handle(t.Context(), command.StartWorkItemCommand{
		TenantID: tid, WorkItemID: id, ActorID: oldRep, OnlyVisibleTo: asOldRep}), command.ErrWorkItemNotFound)
	require.ErrorIs(t, command.NewCancelWorkItemHandler(repo, now).Handle(t.Context(), command.CancelWorkItemCommand{
		TenantID: tid, WorkItemID: id, ActorID: oldRep, Reason: "x", OnlyVisibleTo: asOldRep}), command.ErrWorkItemNotFound)
	asMover := &command.Visibility{Members: []string{mover}, AssignedBy: mover}
	require.NoError(t, command.NewStartWorkItemHandler(repo, now).Handle(t.Context(), command.StartWorkItemCommand{
		TenantID: tid, WorkItemID: id, ActorID: mover, OnlyVisibleTo: asMover}))
}

// I-7 (W7 out of order): event 1 (A to B) fails and goes to the dead-letter queue; event 2 (B to C)
// is applied and finds the tasks still with A; a later replay of event 1 must not hand the tasks to
// B while C holds the lead. They go to the lead's current holder by the watermark, C.
func TestMoveLeadWorkItems_AStaleEventNeverMovesATaskBackwards(t *testing.T) {
	t.Parallel()
	now := func() time.Time { return fixedNow.Add(time.Hour) }
	tid := tenant.ID(uuid.NewString())
	a, b, c, by, lead := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	repo := workitemtest.NewFakeRepository()
	id := workitem.ID(uuid.NewString())
	w, err := workitem.NewAutoCreated(workitem.AutoCreateParams{
		ID: id, TenantID: tid, Type: workitem.TypeCallbackReminder, Title: "Callback",
		AssignedToMembershipID: a, AssignedByMembershipID: a, CreatedByMembershipID: a,
		DueAt: fixedNow.Add(time.Hour), Now: fixedNow, LeadID: lead,
		Source: workitem.Source{Module: "crm", EntityType: "call_log", EntityID: uuid.NewString()},
	})
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), w))
	h := command.NewMoveLeadWorkItemsHandler(repo, workitemtest.NewFakeLeadOwnership(), now)

	// the order is the lead's assignment version, whatever the servers' clocks said (review G4 final M-6)
	v1, v2 := int64(1), int64(2)
	// event 2 first: the tasks are still with A, B holds nothing: no move
	out, err := h.Handle(t.Context(), command.MoveLeadWorkItemsCommand{TenantID: tid, LeadID: lead, From: b, To: c, By: by, Reason: "second", Version: v2})
	require.NoError(t, err)
	require.Zero(t, out.Moved)
	require.Equal(t, a, repo.ByID[id].AssignedToMembershipID())
	// then the replay of event 1: stale, so A's tasks go to C, not to B
	out, err = h.Handle(t.Context(), command.MoveLeadWorkItemsCommand{TenantID: tid, LeadID: lead, From: a, To: b, By: by, Reason: "first", Version: v1})
	require.NoError(t, err)
	require.Equal(t, 1, out.Moved)
	require.Equal(t, c, repo.ByID[id].AssignedToMembershipID(), "the task follows the lead's current holder, never B")
}

func TestMoveLeadWorkItems_FirstAssignmentMovesNothing(t *testing.T) {
	t.Parallel()
	repo := workitemtest.NewFakeRepository()
	out, err := command.NewMoveLeadWorkItemsHandler(repo, workitemtest.NewFakeLeadOwnership(), func() time.Time { return fixedNow }).Handle(t.Context(), command.MoveLeadWorkItemsCommand{
		TenantID: tenant.ID(uuid.NewString()), LeadID: uuid.NewString(), To: uuid.NewString(), By: uuid.NewString(),
	})
	require.NoError(t, err)
	require.Zero(t, out.Moved)
}

func TestAutoCreate_RecordsTheLeadOnTheTask(t *testing.T) {
	t.Parallel()
	repo := workitemtest.NewFakeRepository()
	tid, lead, by := tenant.ID(uuid.NewString()), uuid.NewString(), uuid.NewString()
	wid := workitem.ID(uuid.NewString())
	_, err := command.NewAutoCreateFromCallLogHandler(repo, func() time.Time { return fixedNow }, func() workitem.ID { return wid }).
		Handle(t.Context(), command.AutoCreateFromCallLogCommand{
			TenantID: tid, CallLogID: uuid.NewString(), LoggedByMembershipID: by, CallbackAt: fixedNow.Add(time.Hour), LeadID: lead,
		})
	require.NoError(t, err)
	require.Equal(t, lead, repo.ByID[wid].LeadID())

	wid2 := workitem.ID(uuid.NewString())
	_, err = command.NewAutoCreateFollowUpHandler(repo, func() time.Time { return fixedNow }, func() workitem.ID { return wid2 }).
		Handle(t.Context(), command.AutoCreateFollowUpCommand{
			TenantID: tid, LeadID: lead, ConvertedByMembershipID: by, DueAt: fixedNow.Add(time.Hour),
		})
	require.NoError(t, err)
	require.Equal(t, lead, repo.ByID[wid2].LeadID())
}
