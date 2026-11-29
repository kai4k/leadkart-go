package command_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// holdingsOf counts the fake repository's leads per member and stage, as the SQL reader does.
type holdingsOf struct{ leads *crmleadtest.FakeRepository }

func (h holdingsOf) HoldingsOf(ctx context.Context, tid tenant.ID, member string) (crmlead.Holdings, error) {
	out := crmlead.Holdings{LeadsByStage: map[string]int{}}
	page, err := h.leads.ListPage(ctx, tid, crmlead.ListFilter{AssigneeMembershipID: member}, pagination.Cursor{}, 200)
	if err != nil {
		return out, err
	}
	for _, l := range page.Items {
		out.LeadsByStage[l.Stage().String()]++
	}
	return out, nil
}

type recordedEvents struct{ got []integrationevents.Event }

func (r *recordedEvents) EnqueueInTx(_ context.Context, ev ...integrationevents.Event) error {
	r.got = append(r.got, ev...)
	return nil
}

// onlyThese is a directory where just the listed members are active.
type onlyThese map[string]bool

func (o onlyThese) IsActiveMember(_ context.Context, _ tenancy.ID, m string) (bool, error) {
	return o[m], nil
}

func newHandoverWorld(t *testing.T, active onlyThese) (*bulkWorld, command.MemberHandoverHandler, *recordedEvents) {
	t.Helper()
	w := &bulkWorld{leads: newFakeLeads(), reminders: newFakeReminders(), history: newFakeHistory()}
	w.assign = command.NewAssignLeadHandler(w.leads, w.history, w.reminders, fakeUoW{}, active, fixedTime, newTestHistoryID)
	w.bulk = command.NewBulkAssignLeadsHandler(w.assign, w.leads, fakeUoW{}, uuid.NewString)
	ev := &recordedEvents{}
	return w, command.NewMemberHandoverHandler(w.bulk, holdingsOf{w.leads}, fakeUoW{}, ev), ev
}

func handoverCmd(to, target string, cands ...string) command.MemberHandoverCommand {
	return command.MemberHandoverCommand{
		TenantID: testTenantID, HandoverID: uuid.New(), FromMember: memLeaver, To: to, Target: target,
		Candidates: cands, RequestedBy: memActor, Reason: "Left the company: resigned", At: fixedTime(),
	}
}

func resultOf(t *testing.T, ev *recordedEvents) integrationevents.CrmLeadsHandedOverV1 {
	t.Helper()
	if len(ev.got) != 1 {
		t.Fatalf("events: got %d, want 1", len(ev.got))
	}
	r, ok := ev.got[0].(integrationevents.CrmLeadsHandedOverV1)
	if !ok {
		t.Fatalf("event type %T", ev.got[0])
	}
	return r
}

// ADR 0077: every lead the leaver holds, in any stage, goes to the named receiver and the result
// says how many moved and none stayed.
func TestMemberHandover_MovesEveryLeadToTheTarget(t *testing.T) {
	t.Parallel()
	w, h, ev := newHandoverWorld(t, onlyThese{memHeir: true, memLeaver: true, memActor: true})
	open, won := w.leadOf(t, memLeaver, ""), w.leadOf(t, memLeaver, "converted")

	if err := h.Handle(t.Context(), handoverCmd("manager", memHeir)); err != nil {
		t.Fatal(err)
	}
	if w.holder(t, open) != memHeir || w.holder(t, won) != memHeir {
		t.Fatalf("leads not with the target: %s, %s", w.holder(t, open), w.holder(t, won))
	}
	r := resultOf(t, ev)
	if r.Assigned != 2 || r.Remaining != 0 || r.Chosen != "manager" || r.TargetMembershipID.String() != memHeir {
		t.Fatalf("result: %+v", r)
	}
}

// Auto picks the candidate holding the fewest open leads; a converted lead is not load.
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
	if r := resultOf(t, ev); r.Chosen != "auto" || r.Assigned != 1 {
		t.Fatalf("result: %+v", r)
	}
}

// stubHoldings answers fixed holdings per member.
type stubHoldings map[string]crmlead.Holdings

func (s stubHoldings) HoldingsOf(_ context.Context, _ tenant.ID, member string) (crmlead.Holdings, error) {
	return s[member], nil
}

// Equal load: the candidate who was last given a lead longest ago takes the book, even when the
// other sorts first; a member who was never given one has waited longest.
func TestMemberHandover_AutoTieGoesToTheOneWhoWaitedLongest(t *testing.T) {
	t.Parallel()
	w, _, ev := newHandoverWorld(t, onlyThese{memHeir: true, memActor: true, memLeaver: true, memTeammate: true})
	lead := w.leadOf(t, memLeaver, "")
	h := command.NewMemberHandoverHandler(w.bulk, stubHoldings{
		memHeir:     {LeadsByStage: map[string]int{"new": 2}, LastAssignedAt: fixedTime().Add(-time.Hour)},
		memTeammate: {LeadsByStage: map[string]int{"new": 2}, LastAssignedAt: fixedTime().Add(-48 * time.Hour)},
	}, fakeUoW{}, ev)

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
	if w.holder(t, lead) != memHeir {
		t.Fatal("the team lead did not take the lead")
	}
	if r := resultOf(t, ev); r.Chosen != "manager" {
		t.Fatalf("chosen %q", r.Chosen)
	}
}

// The named member left in between and so did the team lead: the leads stay, and the result
// says fallback with what is left (the handover then reads needs_owner).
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

// A redelivered event finds nothing left to move and moves nothing twice.
func TestMemberHandover_ARedeliveryMovesNothingTwice(t *testing.T) {
	t.Parallel()
	w, h, ev := newHandoverWorld(t, onlyThese{memHeir: true, memLeaver: true, memActor: true})
	lead := w.leadOf(t, memLeaver, "")
	cmd := handoverCmd("manager", memHeir)
	for range 2 {
		if err := h.Handle(t.Context(), cmd); err != nil {
			t.Fatal(err)
		}
	}
	if w.holder(t, lead) != memHeir {
		t.Fatal("lead not with the target")
	}
	if len(ev.got) != 2 || ev.got[1].(integrationevents.CrmLeadsHandedOverV1).Assigned != 0 {
		t.Fatalf("second delivery must report zero moved: %+v", ev.got)
	}
}

const memTeammate = "01923400-0000-7000-8000-cccccccc00a4"
