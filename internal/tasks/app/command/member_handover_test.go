package command_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/handover"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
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

// taskReads answers the hand-over's reads from the fake repository, as the SQL does: the history is
// the moves' events, and leadOwner is each lead's owner of record (tasks.lead_owner).
type taskReads struct {
	w         *bulkWorld
	loads     map[string]handover.Load
	leadOwner map[string]string
	loadReads int
}

func (r *taskReads) open(ctx context.Context, member string) []*workitem.WorkItem {
	page, _ := r.w.repo.ListPage(ctx, r.w.tid, workitem.ListFilter{AssignedToMembershipID: member, OpenOnly: true}, pagination.Cursor{}, 500)
	return page.Items
}

func (r *taskReads) TaskLoads(ctx context.Context, _ tenant.ID, members []string) (map[string]handover.Load, error) {
	r.loadReads++
	out := map[string]handover.Load{}
	for _, m := range members {
		if r.loads != nil {
			out[m] = r.loads[m]
			continue
		}
		out[m] = handover.Load{Open: len(r.open(ctx, m))}
	}
	return out, nil
}

func (r *taskReads) TaskBatch(_ context.Context, _ tenant.ID, batch, from string, receivers []string) (handover.Batch, error) {
	var out handover.Batch
	for _, evs := range r.w.repo.EmittedEventsByID {
		for _, e := range evs {
			ev, ok := e.(workitem.ReassignedEvent)
			if !ok || ev.BatchID != batch || ev.PreviousAssignee != from {
				continue
			}
			out.Moved++
			for _, rc := range receivers {
				if out.FirstReceiver == "" && rc == ev.NewAssigneeMembershipID {
					out.FirstReceiver = rc
				}
			}
		}
	}
	return out, nil
}

func (r *taskReads) TasksLeftWith(ctx context.Context, _ tenant.ID, member string) (int, error) {
	n := 0
	for _, w := range r.open(ctx, member) {
		if w.LeadID() == "" || r.leadOwner[w.LeadID()] != member {
			n++
		}
	}
	return n, nil
}

func (r *taskReads) TasksOnOthersLeads(ctx context.Context, _ tenant.ID, member string, _ int) ([]command.HeldTask, error) {
	var out []command.HeldTask
	for _, w := range r.open(ctx, member) {
		if owner := r.leadOwner[w.LeadID()]; w.LeadID() != "" && owner != "" && owner != member {
			out = append(out, command.HeldTask{ID: w.ID(), LeadOwner: owner})
		}
	}
	return out, nil
}

// taskPerms is who may work tasks; nil means everyone.
type taskPerms map[string]bool

func (p taskPerms) MayWorkTasks(_ context.Context, _ tenant.ID, m string) (bool, error) {
	if p == nil {
		return true, nil
	}
	return p[m], nil
}

// subtrees is a reporting tree: each listed member's subtree.
type subtrees map[string][]string

func (s subtrees) Subtree(_ context.Context, _ tenancy.ID, id string) ([]hierarchy.Node, error) {
	out := []hierarchy.Node{{ID: id, Active: true}}
	for _, m := range s[id] {
		out = append(out, hierarchy.Node{ID: m, Active: true, Depth: 1})
	}
	return out, nil
}

func (w *bulkWorld) holdsOf(t *testing.T, id workitem.ID) string {
	t.Helper()
	wi, err := w.repo.GetByID(t.Context(), w.tid, id)
	require.NoError(t, err)
	return wi.AssignedToMembershipID()
}

func (w *bulkWorld) handoverWith(reads *taskReads, perms taskPerms, team subtrees) (command.MemberHandoverHandler, *recordedHandovers) {
	ev := &recordedHandovers{}
	return command.NewMemberHandoverHandler(command.MemberHandoverDeps{
		Bulk: w.h, Repo: w.repo, Reads: reads, Perms: perms, Team: team, UoW: inlineUoW{}, Enqueuer: ev, Now: func() time.Time { return fixedNow },
	}), ev
}

func (w *bulkWorld) handover(t *testing.T) (command.MemberHandoverHandler, *recordedHandovers) {
	t.Helper()
	return w.handoverWith(&taskReads{w: w}, nil, subtrees{})
}

func (w *bulkWorld) addOpen(t *testing.T, holder string, n int) {
	t.Helper()
	for range n {
		w.addTask(t, holder, "")
	}
}

func (w *bulkWorld) addTask(t *testing.T, holder, lead string) workitem.ID {
	t.Helper()
	wi, err := workitem.NewManual(workitem.NewParams{
		ID: workitem.ID(uuid.NewString()), TenantID: w.tid, Type: workitem.TypeFollowUp, Title: "Call",
		AssignedToMembershipID: holder, AssignedByMembershipID: w.lead, CreatedByMembershipID: w.lead,
		DueAt: fixedNow.Add(time.Hour), Now: fixedNow, LeadID: lead,
	})
	require.NoError(t, err)
	require.NoError(t, w.repo.Add(t.Context(), wi))
	return wi.ID()
}

func (w *bulkWorld) hcmd(to, target string, cands ...string) command.MemberHandoverCommand {
	return command.MemberHandoverCommand{
		TenantID: w.tid,
		Plan: handover.Plan{ID: uuid.NewString(), From: w.leaver, To: to, Target: target, Manager: target, Candidates: cands,
			RequestedBy: w.lead, Reason: "Left the company: resigned"},
		Reach: leadscope.Input{All: true}, At: fixedNow,
	}
}

// ADR 0077: every open task goes to the receiver; finished work never moves.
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

// Auto picks the candidate with the fewest open tasks, from one read of every candidate's load.
func TestMemberHandover_AutoPicksTheLightestLoaded(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t, 2)
	busy, free := uuid.NewString(), uuid.NewString()
	w.addOpen(t, busy, 3)
	w.addOpen(t, free, 1)
	w.h = command.NewBulkReassignWorkItemsHandler(command.NewReassignWorkItemHandler(w.repo, newFakeMemberships(w.leaver, w.to, w.lead, busy, free), func() time.Time { return fixedNow }), w.repo, uuid.NewString)
	reads := &taskReads{w: w}
	h, ev := w.handoverWith(reads, nil, subtrees{})
	require.NoError(t, h.Handle(t.Context(), w.hcmd("auto", w.to, busy, free)))
	for _, id := range w.open {
		require.Equal(t, free, w.holdsOf(t, id))
	}
	require.Equal(t, "auto", ev.got[0].Chosen)
	require.Equal(t, 1, reads.loadReads)
}

// Equal load: the candidate who was last given a task longest ago takes them, even when the other
// sorts first.
func TestMemberHandover_AutoTieGoesToTheOneWhoWaitedLongest(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t, 2)
	a, b := uuid.NewString(), uuid.NewString()
	lo, hi := min(a, b), max(a, b)
	w.h = command.NewBulkReassignWorkItemsHandler(command.NewReassignWorkItemHandler(w.repo, newFakeMemberships(w.leaver, w.to, w.lead, lo, hi), func() time.Time { return fixedNow }), w.repo, uuid.NewString)
	h, _ := w.handoverWith(&taskReads{w: w, loads: map[string]handover.Load{lo: {LastAssignedAt: fixedNow.Add(-time.Hour)}, hi: {LastAssignedAt: fixedNow.Add(-72 * time.Hour)}}}, nil, subtrees{})
	require.NoError(t, h.Handle(t.Context(), w.hcmd("auto", w.to, lo, hi)))
	require.Equal(t, hi, w.holdsOf(t, w.open[0]), "the one who waited longest, though it sorts last")
}

// LVR-I7: a task on a lead the leaver holds follows that lead (crm.lead_assigned.v1), so the job leaves
// it; a task on a lead someone else holds follows THAT lead's owner, in the hand-over's batch, and
// neither is left uncounted.
func TestMemberHandover_ALeadsTasksFollowTheLeadOrItsOwner(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t, 1)
	ownLead, colleaguesLead, colleague := uuid.NewString(), uuid.NewString(), uuid.NewString()
	ownTask := w.addTask(t, w.leaver, ownLead)
	follower := w.addTask(t, w.leaver, colleaguesLead)
	reads := &taskReads{w: w, leadOwner: map[string]string{ownLead: w.leaver, colleaguesLead: colleague}}
	h, ev := w.handoverWith(reads, nil, subtrees{})
	cmd := w.hcmd("manager", w.to)

	require.NoError(t, h.Handle(t.Context(), cmd))

	require.Equal(t, w.to, w.holdsOf(t, w.open[0]), "the unlinked task moved")
	require.Equal(t, w.leaver, w.holdsOf(t, ownTask), "the leaver's own lead's task is the lead event's")
	require.Equal(t, colleague, w.holdsOf(t, follower), "a task on a colleague's lead follows that lead's owner")
	require.Equal(t, 2, ev.got[0].Assigned, "the batch moved the unlinked task and the follower")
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

// LVR-I5, LVR-M3: a redelivery moves nothing twice and still reports the batch.
func TestMemberHandover_ARedeliveryMovesNothingTwiceAndReportsTheBatch(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t, 2)
	h, ev := w.handover(t)
	cmd := w.hcmd("manager", w.to)
	require.NoError(t, h.Handle(t.Context(), cmd))
	require.NoError(t, h.Handle(t.Context(), cmd))
	require.Len(t, ev.got, 2)
	require.Equal(t, 2, ev.got[1].Assigned)
	require.Zero(t, ev.got[1].Remaining)
}

// LVR-I6, LVR-I9: the receiver is re-checked when the work moves: one who lost the permission to work
// tasks, or who is outside the caller's scope, takes nothing.
func TestMemberHandover_TheReceiverIsReCheckedWhenTheWorkMoves(t *testing.T) {
	t.Parallel()
	t.Run("lost the permission", func(t *testing.T) {
		t.Parallel()
		w := newBulkWorld(t, 1)
		h, ev := w.handoverWith(&taskReads{w: w}, taskPerms{w.to: false}, subtrees{})
		require.NoError(t, h.Handle(t.Context(), w.hcmd("manager", w.to)))
		require.Equal(t, w.leaver, w.holdsOf(t, w.open[0]))
		require.Equal(t, "fallback", ev.got[0].Chosen)
	})
	t.Run("outside the caller's team", func(t *testing.T) {
		t.Parallel()
		w := newBulkWorld(t, 1)
		h, ev := w.handoverWith(&taskReads{w: w}, nil, subtrees{w.lead: {w.leaver}})
		cmd := w.hcmd("manager", w.to)
		cmd.Reach = leadscope.Input{Team: true}
		require.NoError(t, h.Handle(t.Context(), cmd))
		require.Equal(t, w.leaver, w.holdsOf(t, w.open[0]))
		require.Equal(t, "fallback", ev.got[0].Chosen)
	})
}
