package command_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/handover"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// handoverReads answers the hand-over's reads from the fake repositories, as the SQL does.
type handoverReads struct {
	w     *bulkWorld
	loads map[string]handover.Load // when set, answers the loads instead of counting
	reads int
}

func (r *handoverReads) leadsOf(ctx context.Context, member string) []*crmlead.CrmLead {
	page, _ := r.w.leads.ListPage(ctx, testTenantID, crmlead.ListFilter{Owner: crmlead.OwnerFilter{Restricted: true, Members: []string{member}}}, pagination.Cursor{}, 200)
	return page.Items
}

func (r *handoverReads) LeadLoads(ctx context.Context, _ tenant.ID, members []string) (map[string]handover.Load, error) {
	r.reads++
	out := map[string]handover.Load{}
	for _, m := range members {
		if r.loads != nil {
			out[m] = r.loads[m]
			continue
		}
		n := 0
		for _, l := range r.leadsOf(ctx, m) {
			if !l.Stage().IsTerminal() {
				n++
			}
		}
		out[m] = handover.Load{Open: n}
	}
	return out, nil
}

func (r *handoverReads) LeadBatch(_ context.Context, _ tenant.ID, batch, from string, receivers []string) (handover.Batch, error) {
	var rows []*assignmenthistory.Entry
	for _, e := range r.w.history.ByID {
		if e.BatchID() == batch && e.PreviousAssignee() == from {
			rows = append(rows, e)
		}
	}
	slices.SortFunc(rows, func(a, b *assignmenthistory.Entry) int { return strings.Compare(a.ID().String(), b.ID().String()) })
	out := handover.Batch{Moved: len(rows)}
	for _, e := range rows {
		if slices.Contains(receivers, e.AssigneeMembershipID()) {
			out.FirstReceiver = e.AssigneeMembershipID()
			break
		}
	}
	return out, nil
}

func (r *handoverReads) held(ctx context.Context, member string) []command.HeldReminder {
	page, _ := r.w.reminders.ListPagePending(ctx, testTenantID, reminder.PendingFilter{AssigneeMembershipID: member}, pagination.Cursor{}, 200)
	var out []command.HeldReminder
	for _, rem := range page.Items {
		l, err := r.w.leads.GetByID(ctx, testTenantID, rem.LeadID())
		if err == nil && l.AssigneeMembershipID() != member {
			out = append(out, command.HeldReminder{ID: rem.ID(), LeadOwner: l.AssigneeMembershipID()})
		}
	}
	return out
}

func (r *handoverReads) LeadsLeftWith(ctx context.Context, _ tenant.ID, member string) (int, error) {
	return len(r.leadsOf(ctx, member)) + len(r.held(ctx, member)), nil
}

func (r *handoverReads) RemindersOnOthersLeads(ctx context.Context, _ tenant.ID, member string, _ int) ([]command.HeldReminder, error) {
	var out []command.HeldReminder
	for _, h := range r.held(ctx, member) {
		if h.LeadOwner != "" {
			out = append(out, h)
		}
	}
	return out, nil
}

// perms is who may work leads.
type perms map[string]bool

func (p perms) MayWorkLeads(_ context.Context, _ tenant.ID, m string) (bool, error) { return p[m], nil }

// team is a reporting tree: each listed member's subtree.
type team map[string][]string

func (t team) Subtree(_ context.Context, _ tenancy.ID, id string) ([]hierarchy.Node, error) {
	out := []hierarchy.Node{{ID: id}}
	for _, m := range t[id] {
		out = append(out, hierarchy.Node{ID: m, Depth: 1})
	}
	return out, nil
}

type recordedEvents struct{ got []integrationevents.Event }

func (r *recordedEvents) EnqueueInTx(_ context.Context, ev ...integrationevents.Event) error {
	r.got = append(r.got, ev...)
	return nil
}

// onlyThese is a directory where just the listed members are still with the company.
type onlyThese map[string]bool

func (o onlyThese) IsCurrentMember(_ context.Context, _ tenancy.ID, m string) (bool, error) {
	return o[m], nil
}

type handoverWorld struct {
	*bulkWorld
	reads *handoverReads
	perms perms
	team  team
	ev    *recordedEvents
}

func newHandoverWorld(t *testing.T, active onlyThese) (*handoverWorld, command.MemberHandoverHandler, *recordedEvents) {
	t.Helper()
	b := &bulkWorld{leads: newFakeLeads(), reminders: newFakeReminders(), history: newFakeHistory()}
	b.assign = command.NewAssignLeadHandler(b.leads, b.history, b.reminders, fakeUoW{}, active, fixedTime, newTestHistoryID)
	b.bulk = command.NewBulkAssignLeadsHandler(b.assign, b.leads, fakeUoW{}, uuid.NewString)
	w := &handoverWorld{bulkWorld: b, reads: &handoverReads{w: b}, perms: perms{}, team: team{}, ev: &recordedEvents{}}
	for m := range active {
		w.perms[m] = true
	}
	return w, w.handler(), w.ev
}

func (w *handoverWorld) handler() command.MemberHandoverHandler {
	return command.NewMemberHandoverHandler(command.MemberHandoverDeps{
		Bulk: w.bulk, Reads: w.reads, Reminders: w.reminders, Perms: w.perms, Team: w.team,
		UoW: fakeUoW{}, Enqueuer: w.ev, Now: fixedTime,
	})
}

func handoverCmd(to, target string, cands ...string) command.MemberHandoverCommand {
	return command.MemberHandoverCommand{
		TenantID: testTenantID,
		Plan: handover.Plan{ID: uuid.NewString(), From: memLeaver, To: to, Target: target, Manager: target, Candidates: cands,
			RequestedBy: memActor, Reason: "Left the company: resigned"},
		Reach: leadscope.Input{All: true}, At: fixedTime(),
	}
}

func resultOf(t *testing.T, ev *recordedEvents) integrationevents.CrmLeadsHandedOverV1 {
	t.Helper()
	if len(ev.got) == 0 {
		t.Fatal("no result event")
	}
	r, ok := ev.got[len(ev.got)-1].(integrationevents.CrmLeadsHandedOverV1)
	if !ok {
		t.Fatalf("event type %T", ev.got[len(ev.got)-1])
	}
	return r
}

// ADR 0077: every lead the leaver holds, in any stage, goes to the receiver, and the result says how
// many moved and none stayed; every history row carries the plan's reason and the hand-over id.
func TestMemberHandover_MovesEveryLeadToTheTarget(t *testing.T) {
	t.Parallel()
	w, h, ev := newHandoverWorld(t, onlyThese{memHeir: true, memLeaver: true, memActor: true})
	open, won := w.leadOf(t, memLeaver, ""), w.leadOf(t, memLeaver, "converted")
	cmd := handoverCmd("manager", memHeir)
	if err := h.Handle(t.Context(), cmd); err != nil {
		t.Fatal(err)
	}
	if w.holder(t, open) != memHeir || w.holder(t, won) != memHeir {
		t.Fatalf("leads not with the target: %s, %s", w.holder(t, open), w.holder(t, won))
	}
	r := resultOf(t, ev)
	if r.Assigned != 2 || r.Remaining != 0 || r.Chosen != "manager" || r.TargetMembershipID.String() != memHeir {
		t.Fatalf("result: %+v", r)
	}
	moved := slices.IndexFunc(w.history.ForLead(testTenantID, open), func(e *assignmenthistory.Entry) bool {
		return e.BatchID() == cmd.Plan.ID && e.Reason() == cmd.Plan.Reason && e.PreviousAssignee() == memLeaver
	})
	if moved < 0 {
		t.Fatal("no history row of the hand-over carries its batch id and reason")
	}
}

// Auto picks the candidate holding the fewest open leads (a converted lead is not load), with one
// read of every candidate's load (LVR-M5).
func TestMemberHandover_AutoPicksTheLightestLoaded(t *testing.T) {
	t.Parallel()
	w, h, ev := newHandoverWorld(t, onlyThese{memHeir: true, memActor: true, memLeaver: true, memTeammate: true})
	lead := w.leadOf(t, memLeaver, "")
	w.leadOf(t, memHeir, "")
	w.leadOf(t, memHeir, "")
	w.leadOf(t, memTeammate, "")
	w.leadOf(t, memTeammate, "converted")
	w.leadOf(t, memTeammate, "converted")
	if err := h.Handle(t.Context(), handoverCmd("auto", memActor, memHeir, memTeammate)); err != nil {
		t.Fatal(err)
	}
	if got := w.holder(t, lead); got != memTeammate {
		t.Fatalf("auto chose %s, want the lighter teammate %s", got, memTeammate)
	}
	if r := resultOf(t, ev); r.Chosen != "auto" || r.Assigned != 1 || w.reads.reads != 1 {
		t.Fatalf("result: %+v, load reads %d", r, w.reads.reads)
	}
}

// Equal load: the candidate who was last given a lead longest ago takes the book.
func TestMemberHandover_AutoTieGoesToTheOneWhoWaitedLongest(t *testing.T) {
	t.Parallel()
	w, h, _ := newHandoverWorld(t, onlyThese{memHeir: true, memActor: true, memLeaver: true, memTeammate: true})
	lead := w.leadOf(t, memLeaver, "")
	w.reads.loads = map[string]handover.Load{
		memHeir:     {Open: 2, LastAssignedAt: fixedTime().Add(-time.Hour)},
		memTeammate: {Open: 2, LastAssignedAt: fixedTime().Add(-48 * time.Hour)},
	}
	if err := h.Handle(t.Context(), handoverCmd("auto", memActor, memHeir, memTeammate)); err != nil {
		t.Fatal(err)
	}
	if got := w.holder(t, lead); got != memTeammate {
		t.Fatalf("chose %s, want the one who waited longest %s", got, memTeammate)
	}
}

// Nobody qualifies for auto: the team lead takes it, and the result says manager.
func TestMemberHandover_AutoWithNoCandidatesFallsToTheTeamLead(t *testing.T) {
	t.Parallel()
	w, h, ev := newHandoverWorld(t, onlyThese{memHeir: true, memActor: true, memLeaver: true})
	lead := w.leadOf(t, memLeaver, "")
	if err := h.Handle(t.Context(), handoverCmd("auto", memHeir)); err != nil {
		t.Fatal(err)
	}
	if w.holder(t, lead) != memHeir || resultOf(t, ev).Chosen != "manager" {
		t.Fatalf("the team lead did not take the lead: %+v", resultOf(t, ev))
	}
}

// The named member left in between and so did the team lead: the leads stay, and the result says
// fallback with what is left (the handover then reads needs_owner).
func TestMemberHandover_NobodyCanTakeItLeavesTheLeads(t *testing.T) {
	t.Parallel()
	w, h, ev := newHandoverWorld(t, onlyThese{memActor: true, memLeaver: true})
	lead := w.leadOf(t, memLeaver, "")
	if err := h.Handle(t.Context(), handoverCmd("member", memHeir)); err != nil {
		t.Fatal(err)
	}
	if w.holder(t, lead) != memLeaver {
		t.Fatal("the lead moved to someone who is not active")
	}
	if r := resultOf(t, ev); r.Chosen != "fallback" || r.Remaining != 1 || r.Assigned != 0 {
		t.Fatalf("result: %+v", r)
	}
}

// LVR-I5: a redelivered event moves nothing twice and still reports what the hand-over moved.
func TestMemberHandover_ARedeliveryMovesNothingTwiceAndReportsTheBatch(t *testing.T) {
	t.Parallel()
	w, h, ev := newHandoverWorld(t, onlyThese{memHeir: true, memLeaver: true, memActor: true})
	lead := w.leadOf(t, memLeaver, "")
	cmd := handoverCmd("manager", memHeir)
	for range 2 {
		if err := h.Handle(t.Context(), cmd); err != nil {
			t.Fatal(err)
		}
	}
	if w.holder(t, lead) != memHeir || len(w.history.ForLead(testTenantID, lead)) != 2 {
		t.Fatal("lead moved twice or not at all")
	}
	if r := resultOf(t, ev); len(ev.got) != 2 || r.Assigned != 1 || r.TargetMembershipID.String() != memHeir {
		t.Fatalf("second delivery must report the batch: %+v", r)
	}
}

// LVR-I5: an auto hand-over that moved part of the book before it was interrupted gives the rest to
// the same receiver on redelivery, although that receiver is now the heavier one.
func TestMemberHandover_ARedeliveredAutoPlanKeepsTheFirstReceiver(t *testing.T) {
	t.Parallel()
	w, h, ev := newHandoverWorld(t, onlyThese{memHeir: true, memActor: true, memLeaver: true, memTeammate: true})
	first, second := w.leadOf(t, memLeaver, ""), w.leadOf(t, memLeaver, "")
	cmd := handoverCmd("auto", memActor, memHeir, memTeammate)
	// the first delivery moved one lead to the teammate (the lightest then) before it stopped
	if _, err := w.bulk.Handle(t.Context(), command.BulkAssignLeadsCommand{TenantID: testTenantID, ToAssignee: memTeammate, ActedBy: memActor,
		Reason: cmd.Plan.Reason, LeadIDs: []crmlead.ID{first}, Scope: scopeAll, BatchID: cmd.Plan.ID}); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		w.leadOf(t, memTeammate, "") // the teammate is now the heaviest
	}
	if err := h.Handle(t.Context(), cmd); err != nil {
		t.Fatal(err)
	}
	if w.holder(t, second) != memTeammate {
		t.Fatalf("the redelivery split the book: the rest went to %s", w.holder(t, second))
	}
	if r := resultOf(t, ev); r.Assigned != 2 || r.Chosen != "auto" || r.TargetMembershipID.String() != memTeammate {
		t.Fatalf("result: %+v", r)
	}
}

// LVR-I6: the receiver's permission to work leads is read when the work moves: one who lost it takes
// nothing, and the work goes on down the chain.
func TestMemberHandover_AReceiverWhoCannotWorkLeadsNowTakesNothing(t *testing.T) {
	t.Parallel()
	w, _, ev := newHandoverWorld(t, onlyThese{memHeir: true, memActor: true, memLeaver: true, memTeammate: true})
	lead := w.leadOf(t, memLeaver, "")
	w.perms[memTeammate] = false
	cmd := handoverCmd("member", memTeammate)
	cmd.Plan.Manager = memHeir
	if err := w.handler().Handle(t.Context(), cmd); err != nil {
		t.Fatal(err)
	}
	if w.holder(t, lead) != memHeir || resultOf(t, ev).Chosen != "manager" {
		t.Fatalf("lead with %s, result %+v", w.holder(t, lead), resultOf(t, ev))
	}
}

// LVR-I9: the moves run inside the deactivating caller's scope: a team-scoped caller's work never goes
// to someone outside their team, whatever the plan names.
func TestMemberHandover_TheWorkStaysInsideTheCallersScope(t *testing.T) {
	t.Parallel()
	w, _, ev := newHandoverWorld(t, onlyThese{memHeir: true, memActor: true, memLeaver: true})
	lead := w.leadOf(t, memLeaver, "")
	w.team[memActor] = []string{memLeaver} // the heir is outside the caller's team
	cmd := handoverCmd("manager", memHeir)
	cmd.Reach = leadscope.Input{Team: true}
	if err := w.handler().Handle(t.Context(), cmd); err != nil {
		t.Fatal(err)
	}
	if w.holder(t, lead) != memLeaver || resultOf(t, ev).Chosen != "fallback" {
		t.Fatalf("lead with %s, result %+v", w.holder(t, lead), resultOf(t, ev))
	}
}

// LVR-I7: a pending reminder the leaver holds on a colleague's lead goes to that lead's owner, in the
// hand-over's batch; one on the leaver's own lead goes with the lead.
func TestMemberHandover_ARemindOnAColleaguesLeadFollowsThatLeadsOwner(t *testing.T) {
	t.Parallel()
	w, h, ev := newHandoverWorld(t, onlyThese{memHeir: true, memActor: true, memLeaver: true, memTeammate: true})
	colleagues := w.leadOf(t, memTeammate, "")
	rem, err := command.NewCreateReminderHandler(w.leads, w.reminders, crmleadtest.InlineTenantUoW{}, fixedTime, newTestReminderID).Handle(t.Context(),
		command.CreateReminderCommand{TenantID: testTenantID, LeadID: colleagues, AssignedToMembershipID: memLeaver, CreatedByMembershipID: memActor, Type: reminder.TypeManual, DueAt: dueAt()})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Handle(t.Context(), handoverCmd("manager", memHeir)); err != nil {
		t.Fatal(err)
	}
	got, err := w.reminders.GetByID(t.Context(), testTenantID, rem.ReminderID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AssignedToMembershipID() != memTeammate {
		t.Fatalf("the reminder is with %s, want the lead's owner %s", got.AssignedToMembershipID(), memTeammate)
	}
	if r := resultOf(t, ev); r.Remaining != 0 {
		t.Fatalf("result: %+v", r)
	}
}

const memTeammate = "01923400-0000-7000-8000-cccccccc00a4"
