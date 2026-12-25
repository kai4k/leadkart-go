package command_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory/assignmenthistorytest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder/remindertest"
)

type bulkWorld struct {
	leads     *crmleadtest.FakeRepository
	reminders *remindertest.FakeRepository
	history   *assignmenthistorytest.FakeRepository
	assign    command.AssignLeadHandler
	bulk      command.BulkAssignLeadsHandler
}

func newBulkWorld(t *testing.T) *bulkWorld {
	t.Helper()
	w := &bulkWorld{leads: newFakeLeads(), reminders: newFakeReminders(), history: newFakeHistory()}
	w.assign = command.NewAssignLeadHandler(w.leads, w.history, w.reminders, fakeUoW{}, everyoneActive{}, fixedTime, newTestHistoryID)
	w.bulk = command.NewBulkAssignLeadsHandler(w.assign, w.leads, fakeUoW{}, uuid.NewString)
	return w
}

// leadOf seeds a lead held by member, optionally ended (converted or lost).
func (w *bulkWorld) leadOf(t *testing.T, member, end string) crmlead.ID {
	t.Helper()
	id := seedLead(t, w.leads)
	if member != "" {
		if _, err := w.assign.Handle(t.Context(), command.AssignLeadCommand{TenantID: testTenantID, LeadID: id, AssigneeMembershipID: member, AssignedByMembershipID: memActor, Scope: scopeAll}); err != nil {
			t.Fatal(err)
		}
	}
	switch end {
	case "converted":
		if err := command.NewConvertLeadHandler(w.leads, fixedTime).Handle(t.Context(), command.ConvertLeadCommand{TenantID: testTenantID, LeadID: id, ConvertedByMembershipID: memActor}); err != nil {
			t.Fatal(err)
		}
	case "lost":
		if err := command.NewLoseLeadHandler(w.leads, fixedTime).Handle(t.Context(), command.LoseLeadCommand{ReasonCode: crmlead.LostOther, TenantID: testTenantID, LeadID: id, LostByMembershipID: memActor, Reason: "no budget"}); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func (w *bulkWorld) holder(t *testing.T, id crmlead.ID) string {
	t.Helper()
	l, err := w.leads.GetByID(t.Context(), testTenantID, id)
	if err != nil {
		t.Fatal(err)
	}
	return l.AssigneeMembershipID()
}

// ADR 0076 L6: one call moves a list of leads in any stage, writes one history row per lead that
// share a batch id, moves the pending reminders, and reports a lead outside the caller's scope as
// skipped (lead_not_found) without touching it.
func TestBulkAssign_ByLeadIDs(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t)
	open, customer, lost := w.leadOf(t, memLeaver, ""), w.leadOf(t, memLeaver, "converted"), w.leadOf(t, memLeaver, "lost")
	someoneElses := w.leadOf(t, memActor, "")
	rem, err := command.NewCreateReminderHandler(w.leads, w.reminders, crmleadtest.InlineTenantUoW{}, fixedTime, newTestReminderID).Handle(t.Context(),
		command.CreateReminderCommand{TenantID: testTenantID, LeadID: open, AssignedToMembershipID: memLeaver, CreatedByMembershipID: memActor, Type: reminder.TypeManual, DueAt: dueAt()})
	if err != nil {
		t.Fatal(err)
	}

	out, err := w.bulk.Handle(t.Context(), command.BulkAssignLeadsCommand{
		TenantID: testTenantID, ToAssignee: memHeir, ActedBy: memActor, Reason: "leaver",
		LeadIDs:        []crmlead.ID{open, customer, lost, someoneElses},
		OnlyAssignedTo: []string{memLeaver}, Scope: scopeAll,
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if out.Assigned != 3 || len(out.Skipped) != 1 || out.Skipped[0].ID != someoneElses || out.Skipped[0].Code != "lead_not_found" || out.BatchID == "" {
		t.Fatalf("result %+v, want 3 assigned, %s skipped as lead_not_found, a batch id", out, someoneElses)
	}
	for _, id := range []crmlead.ID{open, customer, lost} {
		if w.holder(t, id) != memHeir {
			t.Errorf("lead %s still held by %s", id, w.holder(t, id))
		}
		rows := w.history.ForLead(testTenantID, id)
		if inBatch := slices.DeleteFunc(slices.Clone(rows), func(r *assignmenthistory.Entry) bool { return r.BatchID() != out.BatchID }); len(rows) != 2 || len(inBatch) != 1 {
			t.Errorf("lead %s: %d history rows, %d in batch %s, want 2 and 1", id, len(rows), len(inBatch), out.BatchID)
		}
	}
	if w.holder(t, someoneElses) != memActor {
		t.Error("a lead outside the scope moved")
	}
	if got, _ := w.reminders.GetByID(t.Context(), testTenantID, rem.ReminderID); got.AssignedToMembershipID() != memHeir {
		t.Errorf("the pending reminder stayed with %s", got.AssignedToMembershipID())
	}
}

// "Everything of member A", narrowed by stage, capped; Remaining says whether another call is due.
func TestBulkAssign_EverythingOfAMember(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t)
	var held []crmlead.ID
	for range 3 {
		held = append(held, w.leadOf(t, memLeaver, ""))
	}
	customer := w.leadOf(t, memLeaver, "converted")
	other := w.leadOf(t, memActor, "")
	cmd := command.BulkAssignLeadsCommand{TenantID: testTenantID, ToAssignee: memHeir, ActedBy: memActor, Reason: "leaver", FromAssignee: memLeaver, Scope: scopeAll}

	narrowed := cmd
	narrowed.Stages = []crmlead.Stage{crmlead.StageConverted}
	if out, err := w.bulk.Handle(t.Context(), narrowed); err != nil || out.Assigned != 1 || out.Remaining != 0 || w.holder(t, customer) != memHeir {
		t.Fatalf("stage-narrowed: %+v, %v", out, err)
	}

	capped := cmd
	capped.Limit = 2
	out, err := w.bulk.Handle(t.Context(), capped)
	if err != nil || out.Assigned != 2 || out.Remaining != 1 {
		t.Fatalf("capped at 2: %+v, %v, want 2 assigned and 1 remaining", out, err)
	}
	out, err = w.bulk.Handle(t.Context(), capped)
	if err != nil || out.Assigned != 1 || out.Remaining != 0 {
		t.Fatalf("second call: %+v, %v, want 1 assigned and nothing remaining", out, err)
	}
	for _, id := range held {
		if w.holder(t, id) != memHeir {
			t.Errorf("lead %s not moved", id)
		}
	}
	if w.holder(t, other) != memActor {
		t.Error("another member's lead moved")
	}
}

// A lead already with the target counts as assigned and writes no history; an ineligible target
// refuses the whole call (ADR 0076 W5) before anything moves.
func TestBulkAssign_TargetRules(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t)
	already, mine := w.leadOf(t, memHeir, ""), w.leadOf(t, memLeaver, "")
	out, err := w.bulk.Handle(t.Context(), command.BulkAssignLeadsCommand{TenantID: testTenantID, ToAssignee: memHeir, ActedBy: memActor, Reason: "r", LeadIDs: []crmlead.ID{already, mine}, Scope: scopeAll})
	if err != nil || out.Assigned != 2 {
		t.Fatalf("with one already there: %+v, %v", out, err)
	}
	if rows := w.history.ForLead(testTenantID, already); len(rows) != 1 {
		t.Errorf("the lead already with the target got %d history rows, want its 1 original", len(rows))
	}

	next := w.leadOf(t, memLeaver, "")
	ownScope := leadscope.Resolve(leadscope.Input{MembershipID: memActor}, nil)
	_, err = w.bulk.Handle(t.Context(), command.BulkAssignLeadsCommand{TenantID: testTenantID, ToAssignee: memHeir, ActedBy: memActor, Reason: "r", LeadIDs: []crmlead.ID{next},
		Scope: ownScope}) // an own scope hands a lead to nobody else
	if !errors.Is(err, command.ErrAssigneeNotEligible) || w.holder(t, next) != memLeaver {
		t.Fatalf("ineligible target: %v, holder %s", err, w.holder(t, next))
	}
	_, err = w.bulk.Handle(t.Context(), command.BulkAssignLeadsCommand{TenantID: testTenantID, ToAssignee: memHeir, ActedBy: memActor, Reason: "r", Scope: scopeAll})
	if err == nil {
		t.Error("a call with neither lead ids nor a source member was accepted")
	}
}

// spyLeads records the order leads are locked (UpdateByID) and the filters of every list.
type spyLeads struct {
	crmlead.Repository
	locked  []crmlead.ID
	filters []crmlead.ListFilter
}

func (s *spyLeads) UpdateByID(ctx context.Context, tid tenancy.ID, id crmlead.ID, fn func(*crmlead.CrmLead) (bool, error)) error {
	s.locked = append(s.locked, id)
	return s.Repository.UpdateByID(ctx, tid, id, fn)
}

func (s *spyLeads) ListPage(ctx context.Context, tid tenancy.ID, f crmlead.ListFilter, c pagination.Cursor, n int) (pagination.Page[*crmlead.CrmLead], error) {
	s.filters = append(s.filters, f)
	return s.Repository.ListPage(ctx, tid, f, c, n)
}

func (w *bulkWorld) spied() *spyLeads {
	spy := &spyLeads{Repository: w.leads}
	w.assign = command.NewAssignLeadHandler(spy, w.history, w.reminders, fakeUoW{}, everyoneActive{}, fixedTime, newTestHistoryID)
	w.bulk = command.NewBulkAssignLeadsHandler(w.assign, spy, fakeUoW{}, uuid.NewString)
	return spy
}

// M-1: a named id listed twice, not next to itself, moves and counts once.
func TestBulkAssign_NonAdjacentDuplicateIDsCountOnce(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t)
	a, b := w.leadOf(t, memLeaver, ""), w.leadOf(t, memLeaver, "")
	out, err := w.bulk.Handle(t.Context(), command.BulkAssignLeadsCommand{TenantID: testTenantID, ToAssignee: memHeir, ActedBy: memActor, Reason: "r", LeadIDs: []crmlead.ID{a, b, a}, Scope: scopeAll})
	if err != nil || out.Assigned != 2 {
		t.Fatalf("[a b a]: %+v, %v, want 2 assigned", out, err)
	}
}

// M-2: leads are locked in id order whatever order the caller named them, so two overlapping
// calls cannot deadlock on each other.
func TestBulkAssign_LocksLeadsInIDOrder(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t)
	var ids []crmlead.ID
	for range 4 {
		ids = append(ids, w.leadOf(t, memLeaver, ""))
	}
	spy := w.spied()
	named := []crmlead.ID{ids[2], ids[0], ids[3], ids[1]}
	if _, err := w.bulk.Handle(t.Context(), command.BulkAssignLeadsCommand{TenantID: testTenantID, ToAssignee: memHeir, ActedBy: memActor, Reason: "r", LeadIDs: named, Scope: scopeAll}); err != nil {
		t.Fatal(err)
	}
	if !slices.IsSorted(spy.locked) {
		t.Fatalf("locked in order %v, want ascending", spy.locked)
	}
}

// M-3: a lead that moved to someone else between the selection and its turn is not pulled back
// from the new holder: the single assignment refuses a stale expectation (the bulk call skips it
// as lead_moved).
func TestAssign_RefusesALeadThatMovedSinceSelection(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t)
	id := w.leadOf(t, memLeaver, "")
	_, err := w.assign.Handle(t.Context(), command.AssignLeadCommand{TenantID: testTenantID, LeadID: id, AssigneeMembershipID: memHeir, AssignedByMembershipID: memActor, ExpectedAssignee: memActor, Scope: scopeAll})
	if !errors.Is(err, command.ErrLeadMoved) || w.holder(t, id) != memLeaver {
		t.Fatalf("assign with a stale expectation: %v, holder %s, want ErrLeadMoved and no move", err, w.holder(t, id))
	}
}

// M-5: the stage filter reaches the list query, so a member's whole book is never paged through.
func TestBulkAssign_StagesAreFilteredByTheListQuery(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t)
	w.leadOf(t, memLeaver, "converted")
	w.leadOf(t, memLeaver, "lost")
	w.leadOf(t, memLeaver, "")
	spy := w.spied()
	out, err := w.bulk.Handle(t.Context(), command.BulkAssignLeadsCommand{TenantID: testTenantID, ToAssignee: memHeir, ActedBy: memActor, Reason: "r", FromAssignee: memLeaver,
		Stages: []crmlead.Stage{crmlead.StageConverted, crmlead.StageLost}, Scope: scopeAll})
	if err != nil || out.Assigned != 2 {
		t.Fatalf("two stages: %+v, %v", out, err)
	}
	if len(spy.filters) == 0 || len(spy.filters[0].Stages) != 2 {
		t.Fatalf("list filters %+v, want Stages pushed into the query", spy.filters)
	}
}

// memNewRep is the replacement hire who takes the book a leaver left (ADR 0077, "assign the whole book").
const memNewRep = "01923400-0000-7000-8000-cccccccc00a4"

// The book a leaver left is one handover id: a bulk call that names it moves every lead of the batch
// to the new rep in one call, whoever holds them now; the leads the rep already holds are not left
// to do, so a repeat finds nothing and a lead of another batch is never touched.
func TestBulkAssign_ByBatch(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t)
	a, b := w.leadOf(t, memLeaver, ""), w.leadOf(t, memLeaver, "converted")
	elsewhere := w.leadOf(t, memActor, "")
	first, err := w.bulk.Handle(t.Context(), command.BulkAssignLeadsCommand{
		TenantID: testTenantID, ToAssignee: memHeir, ActedBy: memActor, Reason: "Left the company", FromAssignee: memLeaver, Scope: scopeAll})
	if err != nil || first.Assigned != 2 {
		t.Fatalf("the handover: %+v, %v", first, err)
	}

	cmd := command.BulkAssignLeadsCommand{TenantID: testTenantID, ToAssignee: memNewRep, ActedBy: memActor, Reason: "Replacement hire", FromBatch: first.BatchID, Scope: scopeAll}
	out, err := w.bulk.Handle(t.Context(), cmd)
	if err != nil || out.Assigned != 2 || out.Remaining != 0 {
		t.Fatalf("the whole book: %+v, %v, want 2 assigned and none remaining", out, err)
	}
	for _, id := range []crmlead.ID{a, b} {
		if w.holder(t, id) != memNewRep {
			t.Errorf("lead %s held by %s, want the new rep", id, w.holder(t, id))
		}
	}
	if w.holder(t, elsewhere) != memActor {
		t.Error("a lead outside the batch moved")
	}
	again, err := w.bulk.Handle(t.Context(), cmd)
	if err != nil || again.Assigned != 0 || again.Remaining != 0 {
		t.Fatalf("a repeat: %+v, %v, want nothing left to do", again, err)
	}
}

// A batch is a third, exclusive way to select leads.
func TestBulkAssign_BatchIsExclusive(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t)
	id := w.leadOf(t, memLeaver, "")
	for name, cmd := range map[string]command.BulkAssignLeadsCommand{
		"with lead ids":        {LeadIDs: []crmlead.ID{id}, FromBatch: "b"},
		"with a source member": {FromAssignee: memLeaver, FromBatch: "b"},
	} {
		cmd.TenantID, cmd.ToAssignee, cmd.ActedBy, cmd.Reason, cmd.Scope = testTenantID, memHeir, memActor, "r", scopeAll
		if _, err := w.bulk.Handle(t.Context(), cmd); !errors.Is(err, command.ErrBulkSelection) {
			t.Errorf("%s: %v, want ErrBulkSelection", name, err)
		}
	}
}
