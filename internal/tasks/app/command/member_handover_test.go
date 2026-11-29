package command_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem/workitemtest"
	"github.com/leadkart/leadkart-go/internal/tasks/integrationevents"
)

type recordedHandovers struct {
	got []integrationevents.WorkItemsHandedOverV1
}

func (r *recordedHandovers) EnqueueInTx(_ context.Context, ev ...integrationevents.Event) error {
	for _, e := range ev {
		r.got = append(r.got, e.(integrationevents.WorkItemsHandedOverV1))
	}
	return nil
}

type inlineUoW struct{}

func (inlineUoW) WithinTx(ctx context.Context, _ pg.TxScope, fn func(context.Context) error) error {
	return fn(ctx)
}

func (w *bulkWorld) holdsOf(t *testing.T, id workitem.ID) string {
	t.Helper()
	wi, err := w.repo.GetByID(t.Context(), w.tid, id)
	require.NoError(t, err)
	return wi.AssignedToMembershipID()
}

func (w *bulkWorld) handover(t *testing.T) (command.MemberHandoverHandler, *recordedHandovers) {
	t.Helper()
	ev := &recordedHandovers{}
	return command.NewMemberHandoverHandler(w.h, w.repo, inlineUoW{}, ev), ev
}

func (w *bulkWorld) addOpen(t *testing.T, holder string, n int) {
	t.Helper()
	for range n {
		wi, err := workitem.NewManual(workitem.NewParams{
			ID: workitem.ID(uuid.NewString()), TenantID: w.tid, Type: workitem.TypeFollowUp, Title: "Call",
			AssignedToMembershipID: holder, AssignedByMembershipID: w.lead, CreatedByMembershipID: w.lead,
			DueAt: fixedNow.Add(time.Hour), Now: fixedNow,
		})
		require.NoError(t, err)
		require.NoError(t, w.repo.Add(t.Context(), wi))
	}
}

func (w *bulkWorld) hcmd(to, target string, cands ...string) command.MemberHandoverCommand {
	return command.MemberHandoverCommand{
		TenantID: w.tid, HandoverID: uuid.New(), FromMember: w.leaver, To: to, Target: target,
		Candidates: cands, RequestedBy: w.lead, Reason: "Left the company: resigned", At: fixedNow,
	}
}

// ADR 0077: every open task goes to the named receiver; finished work never moves.
func TestMemberHandover_MovesEveryOpenTask(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t, 3)
	h, ev := w.handover(t)
	require.NoError(t, h.Handle(t.Context(), w.hcmd("manager", w.to)))
	for _, id := range w.open {
		require.Equal(t, w.to, w.holdsOf(t, id))
	}
	require.Equal(t, w.leaver, w.holdsOf(t, w.done), "finished work stays attributed")
	require.Len(t, ev.got, 1)
	require.Equal(t, 3, ev.got[0].Assigned)
	require.Zero(t, ev.got[0].Remaining)
	require.Equal(t, "manager", ev.got[0].Chosen)
}

// Auto picks the candidate with the fewest open tasks.
func TestMemberHandover_AutoPicksTheLightestLoaded(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t, 2)
	busy, free := uuid.NewString(), uuid.NewString()
	w.addOpen(t, busy, 3)
	w.addOpen(t, free, 1)
	w.h = command.NewBulkReassignWorkItemsHandler(command.NewReassignWorkItemHandler(w.repo, newFakeMemberships(w.leaver, w.to, w.lead, busy, free), func() time.Time { return fixedNow }), w.repo, uuid.NewString)
	h, ev := w.handover(t)
	require.NoError(t, h.Handle(t.Context(), w.hcmd("auto", w.to, busy, free)))
	for _, id := range w.open {
		require.Equal(t, free, w.holdsOf(t, id))
	}
	require.Equal(t, "auto", ev.got[0].Chosen)
}

// lastAssigned adds when each member was last given a task to the fake repository's counts.
type lastAssigned struct {
	*workitemtest.FakeRepository
	at map[string]time.Time
}

func (l lastAssigned) CountOpenByState(ctx context.Context, tid tenant.ID, assignee string) (workitem.OpenCounts, error) {
	c, err := l.FakeRepository.CountOpenByState(ctx, tid, assignee)
	c.LastAssignedAt = l.at[assignee]
	return c, err
}

// Equal load: the candidate who was last given a task longest ago takes them, even when the other
// sorts first.
func TestMemberHandover_AutoTieGoesToTheOneWhoWaitedLongest(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t, 2)
	a, b := uuid.NewString(), uuid.NewString()
	lo, hi := min(a, b), max(a, b)
	w.h = command.NewBulkReassignWorkItemsHandler(command.NewReassignWorkItemHandler(w.repo, newFakeMemberships(w.leaver, w.to, w.lead, lo, hi), func() time.Time { return fixedNow }), w.repo, uuid.NewString)
	ev := &recordedHandovers{}
	h := command.NewMemberHandoverHandler(w.h, lastAssigned{w.repo, map[string]time.Time{lo: fixedNow.Add(-time.Hour), hi: fixedNow.Add(-72 * time.Hour)}}, inlineUoW{}, ev)

	require.NoError(t, h.Handle(t.Context(), w.hcmd("auto", w.to, lo, hi)))
	require.Equal(t, hi, w.holdsOf(t, w.open[0]), "the one who waited longest, though it sorts last")
}

// A lead's tasks follow the lead (crm.lead_assigned.v1): the handover leaves them to that event, so
// no task is ever moved by two owners, and they are not counted as left behind.
func TestMemberHandover_LeavesALeadsTasksToTheLeadEvent(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t, 1)
	leadTask, err := workitem.NewManual(workitem.NewParams{
		ID: workitem.ID(uuid.NewString()), TenantID: w.tid, Type: workitem.TypeFollowUp, Title: "Call the lead",
		AssignedToMembershipID: w.leaver, AssignedByMembershipID: w.lead, CreatedByMembershipID: w.lead,
		DueAt: fixedNow.Add(time.Hour), Now: fixedNow, LeadID: uuid.NewString(),
	})
	require.NoError(t, err)
	require.NoError(t, w.repo.Add(t.Context(), leadTask))
	h, ev := w.handover(t)

	require.NoError(t, h.Handle(t.Context(), w.hcmd("manager", w.to)))

	require.Equal(t, w.to, w.holdsOf(t, w.open[0]), "the unlinked task moved")
	require.Equal(t, w.leaver, w.holdsOf(t, leadTask.ID()), "the lead's task is the lead event's")
	require.Equal(t, 1, ev.got[0].Assigned)
	require.Zero(t, ev.got[0].Remaining)
}

// No receiver can take the work: the tasks stay and the result says fallback.
func TestMemberHandover_NobodyCanTakeItLeavesTheTasks(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t, 2)
	h, ev := w.handover(t)
	gone := uuid.NewString() // not an active member
	require.NoError(t, h.Handle(t.Context(), w.hcmd("member", gone)))
	require.Equal(t, "fallback", ev.got[0].Chosen)
	require.Equal(t, 2, ev.got[0].Remaining)
	require.Equal(t, w.leaver, w.holdsOf(t, w.open[0]))
}

// A redelivery finds nothing left to move.
func TestMemberHandover_ARedeliveryMovesNothingTwice(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t, 2)
	h, ev := w.handover(t)
	cmd := w.hcmd("manager", w.to)
	require.NoError(t, h.Handle(t.Context(), cmd))
	require.NoError(t, h.Handle(t.Context(), cmd))
	require.Len(t, ev.got, 2)
	require.Zero(t, ev.got[1].Assigned)
}
