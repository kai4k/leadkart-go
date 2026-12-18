package command_test

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"

	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder/remindertest"
)

type bulkRig struct {
	leads     *crmleadtest.FakeRepository
	reminders *remindertest.FakeRepository
	stage     command.BulkChangeStageHandler
	temp      command.BulkChangeTemperatureHandler
	remind    command.BulkAddReminderHandler
	batches   int
}

func newBulkRig() *bulkRig {
	r := &bulkRig{leads: newFakeLeads(), reminders: newFakeReminders()}
	batch := func() string { r.batches++; return "01923400-0000-7000-8000-" + fmt.Sprintf("%012d", r.batches) }
	r.stage = command.NewBulkChangeStageHandler(command.NewChangeLeadStageHandler(r.leads, fixedTime), command.NewLoseLeadHandler(r.leads, fixedTime), command.NewConvertLeadHandler(r.leads, fixedTime), batch)
	r.temp = command.NewBulkChangeTemperatureHandler(command.NewChangeLeadTemperatureHandler(r.leads, fixedTime), batch)
	r.remind = command.NewBulkAddReminderHandler(command.NewCreateReminderHandler(r.leads, r.reminders, crmleadtest.InlineTenantUoW{}, fixedTime, newTestReminderID))
	return r
}

func (r *bulkRig) sel(ids ...crmlead.ID) command.BulkLeadsSelection {
	return command.BulkLeadsSelection{TenantID: testTenantID, LeadIDs: ids, ChangedBy: memActor}
}

// A lead the caller cannot see is named lead_not_found; a lost lead is lead_terminal; the rest move.
func TestBulkStage_SkipsUnseenAndTerminal(t *testing.T) {
	t.Parallel()
	r := newBulkRig()
	ok, mine, gone := seedLead(t, r.leads), seedLead(t, r.leads), seedLeadAt(t, r.leads, crmlead.StageLost)
	require := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	require(r.leads.UpdateByID(t.Context(), testTenantID, mine, func(l *crmlead.CrmLead) (bool, error) {
		return true, l.Assign(memHeir, memActor, "", fixedTime())
	}))
	sel := r.sel(ok, mine, gone, "00000000-0000-7000-8000-00000000dead")
	sel.OnlyAssignedTo = []string{memHeir}
	out, err := r.stage.Handle(t.Context(), command.BulkChangeStageCommand{BulkLeadsSelection: sel, Stage: crmlead.StageContacted})
	require(err)
	if out.Changed != 1 || len(out.Skipped) != 3 {
		t.Fatalf("changed %d skipped %v, want 1 changed and 3 skipped", out.Changed, out.Skipped)
	}
	codes := map[crmlead.ID]string{}
	for _, s := range out.Skipped {
		codes[s.ID] = s.Code
	}
	if codes[ok] != command.SkipCodeLeadNotFound || codes[gone] != command.SkipCodeLeadNotFound {
		t.Fatalf("outside the scope: %v, want lead_not_found for both (a lost lead outside the scope too)", codes)
	}
	if got, _ := r.leads.GetByID(t.Context(), testTenantID, mine); got.Stage() != crmlead.StageContacted {
		t.Fatalf("the lead in scope is at %s", got.Stage())
	}
	// in full scope (a lead already at the stage is unchanged, not changed) the lost lead is terminal, a backtrack is not allowed, lost needs its reason, converted converts
	out, err = r.stage.Handle(t.Context(), command.BulkChangeStageCommand{BulkLeadsSelection: r.sel(ok, mine, gone), Stage: crmlead.StageNew})
	require(err)
	codes = map[crmlead.ID]string{}
	for _, s := range out.Skipped {
		codes[s.ID] = s.Code
	}
	if out.Changed != 0 || codes[ok] != command.SkipCodeUnchanged || codes[mine] != command.SkipCodeStageNotAllowed || codes[gone] != command.SkipCodeLeadTerminal {
		t.Fatalf("changed %d skipped %v", out.Changed, codes)
	}
	if _, err := r.stage.Handle(t.Context(), command.BulkChangeStageCommand{BulkLeadsSelection: r.sel(ok), Stage: crmlead.StageLost}); !errors.Is(err, crmlead.ErrInvalid) {
		t.Fatalf("lost without a reason: %v", err)
	}
	out, err = r.stage.Handle(t.Context(), command.BulkChangeStageCommand{BulkLeadsSelection: r.sel(ok), Stage: crmlead.StageLost, LostReason: "bought elsewhere"})
	require(err)
	if got, _ := r.leads.GetByID(t.Context(), testTenantID, ok); out.Changed != 1 || got.Stage() != crmlead.StageLost || got.LostReason() != "bought elsewhere" {
		t.Fatalf("lost: changed %d stage %s", out.Changed, got.Stage())
	}
}

// One call is one batch id, a repeated id counts once, every lead gets its own event naming who changed it, and a
// lost lead takes no temperature.
func TestBulkTemperature_OneTransactionOneBatch(t *testing.T) {
	t.Parallel()
	r := newBulkRig()
	a, b, gone := seedLead(t, r.leads), seedLead(t, r.leads), seedLeadAt(t, r.leads, crmlead.StageLost)
	out, err := r.temp.Handle(t.Context(), command.BulkChangeTemperatureCommand{BulkLeadsSelection: r.sel(a, b, a, gone), Temperature: crmlead.TemperatureHot})
	if err != nil {
		t.Fatal(err)
	}
	if out.BatchID != "01923400-0000-7000-8000-000000000001" || out.Changed != 2 || len(out.Skipped) != 1 || out.Skipped[0].Code != command.SkipCodeLeadTerminal {
		t.Fatalf("answer %+v", out)
	}
	for _, id := range []crmlead.ID{a, b} {
		if got, _ := r.leads.GetByID(t.Context(), testTenantID, id); got.Temperature() != crmlead.TemperatureHot {
			t.Fatalf("lead %s at %s", id, got.Temperature())
		}
	}
}

// Each lead gets one manual reminder: for its owner, else for the caller; a lost lead takes none.
func TestBulkReminders_OnePerLeadForItsOwnerElseTheCaller(t *testing.T) {
	t.Parallel()
	r := newBulkRig()
	owned, free, gone := seedLead(t, r.leads), seedLead(t, r.leads), seedLeadAt(t, r.leads, crmlead.StageLost)
	if err := r.leads.UpdateByID(t.Context(), testTenantID, owned, func(l *crmlead.CrmLead) (bool, error) {
		return true, l.Assign(memHeir, memActor, "", fixedTime())
	}); err != nil {
		t.Fatal(err)
	}
	out, err := r.remind.Handle(t.Context(), command.BulkAddReminderCommand{BulkLeadsSelection: r.sel(owned, free, gone), DueAt: dueAt(), Notes: "call back", CommandID: "01923400-0000-7000-8000-0000000000c1"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Changed != 2 || len(out.Skipped) != 1 || out.Skipped[0].ID != gone || out.Skipped[0].Code != command.SkipCodeLeadTerminal {
		t.Fatalf("answer %+v", out)
	}
	assignee := map[crmlead.ID]string{}
	for _, rem := range r.reminders.ByID {
		if rem.Type() != reminder.TypeManual {
			t.Fatalf("type %s", rem.Type())
		}
		assignee[rem.LeadID()] = rem.AssignedToMembershipID()
	}
	if len(assignee) != 2 || assignee[owned] != memHeir || assignee[free] != memActor {
		t.Fatalf("assignees %v, want the owner's and the caller's", assignee)
	}
}

// 200 leads are a call; 201 is too_many_leads and changes nothing.
func TestBulkChange_TooManyIsRefusedBeforeAnyLeadChanges(t *testing.T) {
	t.Parallel()
	r := newBulkRig()
	first := seedLead(t, r.leads)
	ids := []crmlead.ID{first}
	for i := range command.MaxBulkChangeLeads {
		ids = append(ids, crmlead.ID("01923400-0000-7000-8000-"+strconv.Itoa(100000000000+i)))
	}
	_, err := r.temp.Handle(t.Context(), command.BulkChangeTemperatureCommand{BulkLeadsSelection: r.sel(ids...), Temperature: crmlead.TemperatureHot})
	if !errors.Is(err, command.ErrBulkTooMany) {
		t.Fatalf("201 leads: %v", err)
	}
	if got, _ := r.leads.GetByID(t.Context(), testTenantID, first); got.Temperature() == crmlead.TemperatureHot {
		t.Fatal("a refused call changed a lead")
	}
	out, err := r.temp.Handle(t.Context(), command.BulkChangeTemperatureCommand{BulkLeadsSelection: r.sel(ids[:command.MaxBulkChangeLeads]...), Temperature: crmlead.TemperatureHot})
	if err != nil || out.Changed != 1 || len(out.Skipped) != command.MaxBulkChangeLeads-1 {
		t.Fatalf("200 leads: %v %+v", err, out.Changed)
	}
}

// A lead already at the target is named unchanged, never counted as changed, and writes no event.
func TestBulkChange_ALeadAlreadyThereIsUnchanged(t *testing.T) {
	t.Parallel()
	r := newBulkRig()
	a, b := seedLead(t, r.leads), seedLead(t, r.leads)
	if _, err := r.temp.Handle(t.Context(), command.BulkChangeTemperatureCommand{BulkLeadsSelection: r.sel(a), Temperature: crmlead.TemperatureHot}); err != nil {
		t.Fatal(err)
	}
	out, err := r.temp.Handle(t.Context(), command.BulkChangeTemperatureCommand{BulkLeadsSelection: r.sel(a, b), Temperature: crmlead.TemperatureHot})
	if err != nil {
		t.Fatal(err)
	}
	if out.Changed != 1 || len(out.Skipped) != 1 || out.Skipped[0].ID != a || out.Skipped[0].Code != command.SkipCodeUnchanged {
		t.Fatalf("temperature: %+v", out)
	}
	out, err = r.stage.Handle(t.Context(), command.BulkChangeStageCommand{BulkLeadsSelection: r.sel(a), Stage: crmlead.StageNew})
	if err != nil {
		t.Fatal(err)
	}
	if out.Changed != 0 || len(out.Skipped) != 1 || out.Skipped[0].Code != command.SkipCodeUnchanged {
		t.Fatalf("stage: %+v", out)
	}
}

// Every event a bulk call writes names the call, so the call's leads group downstream.
func TestBulkChange_TheEventsNameTheBatch(t *testing.T) {
	t.Parallel()
	r := newBulkRig()
	a := seedLead(t, r.leads)
	out, err := r.stage.Handle(t.Context(), command.BulkChangeStageCommand{BulkLeadsSelection: r.sel(a), Stage: crmlead.StageContacted})
	if err != nil {
		t.Fatal(err)
	}
	tout, err := r.temp.Handle(t.Context(), command.BulkChangeTemperatureCommand{BulkLeadsSelection: r.sel(a), Temperature: crmlead.TemperatureHot})
	if err != nil {
		t.Fatal(err)
	}
	var stageBatch, tempBatch string
	for _, e := range r.leads.EmittedEventsByLead[a] {
		switch e := e.(type) {
		case crmlead.StageChangedEvent:
			stageBatch = e.BatchID
		case crmlead.TemperatureChangedEvent:
			tempBatch = e.BatchID
		}
	}
	if stageBatch != out.BatchID || tempBatch != tout.BatchID || out.BatchID == "" {
		t.Fatalf("batches: stage event %q (call %q), temperature event %q (call %q)", stageBatch, out.BatchID, tempBatch, tout.BatchID)
	}
}

// A reminder id is derived from the lead and the call's command id: the call retried after it failed midway adds
// nothing twice, and a second call (another command id) adds its own.
type failingReminders struct {
	reminder.Repository
	failAt, added int
}

func (f *failingReminders) Add(ctx context.Context, rem *reminder.Reminder) error {
	if f.added++; f.added == f.failAt {
		return errors.New("transient")
	}
	return f.Repository.Add(ctx, rem)
}

func TestBulkReminders_ARetriedCallAddsNothingTwice(t *testing.T) {
	t.Parallel()
	r := newBulkRig()
	failing := &failingReminders{Repository: r.reminders, failAt: 3}
	remind := command.NewBulkAddReminderHandler(command.NewCreateReminderHandler(r.leads, failing, crmleadtest.InlineTenantUoW{}, fixedTime, newTestReminderID))
	ids := []crmlead.ID{seedLead(t, r.leads), seedLead(t, r.leads), seedLead(t, r.leads), seedLead(t, r.leads)}
	call := func(commandID string) (command.BulkChangeResult, error) {
		return remind.Handle(t.Context(), command.BulkAddReminderCommand{BulkLeadsSelection: r.sel(ids...), DueAt: dueAt(), CommandID: commandID})
	}
	const cmd1 = "01923400-0000-7000-8000-0000000000c1"
	if _, err := call(cmd1); err == nil {
		t.Fatal("the injected failure did not surface")
	}
	if len(r.reminders.ByID) != 2 {
		t.Fatalf("after the failure: %d reminders, want the 2 before it", len(r.reminders.ByID))
	}
	out, err := call(cmd1) // the retry, same command id
	if err != nil {
		t.Fatal(err)
	}
	if out.Changed != 4 || len(r.reminders.ByID) != 4 {
		t.Fatalf("retry: changed %d, %d reminders, want 4 and 4 (one per lead)", out.Changed, len(r.reminders.ByID))
	}
	if _, err := call("01923400-0000-7000-8000-0000000000c2"); err != nil || len(r.reminders.ByID) != 8 {
		t.Fatalf("another call: %v, %d reminders, want 8", err, len(r.reminders.ByID))
	}
}

func TestBulkReminders_TheCreatedEventNamesTheBatchAndACommandIDIsRequired(t *testing.T) {
	t.Parallel()
	r := newBulkRig()
	a := seedLead(t, r.leads)
	if _, err := r.remind.Handle(t.Context(), command.BulkAddReminderCommand{BulkLeadsSelection: r.sel(a), DueAt: dueAt()}); !errors.Is(err, command.ErrBulkCommandIDRequired) {
		t.Fatalf("no command id: %v, want ErrBulkCommandIDRequired", err)
	}
	out, err := r.remind.Handle(t.Context(), command.BulkAddReminderCommand{BulkLeadsSelection: r.sel(a), DueAt: dueAt(), CommandID: "01923400-0000-7000-8000-0000000000c1"})
	if err != nil {
		t.Fatal(err)
	}
	var got string
	for _, evs := range r.reminders.EmittedEventsByReminder {
		for _, e := range evs {
			if c, ok := e.(reminder.CreatedEvent); ok {
				got = c.BatchID
			}
		}
	}
	if got != out.BatchID || got == "" {
		t.Fatalf("created event batch %q, call %q", got, out.BatchID)
	}
}

// The reminder's assignee (owner, else the caller) is read under the lead's lock inside CreateReminder: the bulk
// handler takes no lead repository, so it cannot read the owner before the transaction.
func TestBulkReminders_TheOwnerIsResolvedInsideTheLockedRead(t *testing.T) {
	t.Parallel()
	r := newBulkRig()
	owned := seedLead(t, r.leads)
	if err := r.leads.UpdateByID(t.Context(), testTenantID, owned, func(l *crmlead.CrmLead) (bool, error) {
		return true, l.Assign(memHeir, memActor, "", fixedTime())
	}); err != nil {
		t.Fatal(err)
	}
	remind := command.NewBulkAddReminderHandler(command.NewCreateReminderHandler(r.leads, r.reminders, crmleadtest.InlineTenantUoW{}, fixedTime, newTestReminderID))
	if _, err := remind.Handle(t.Context(), command.BulkAddReminderCommand{BulkLeadsSelection: r.sel(owned), DueAt: dueAt(), CommandID: "01923400-0000-7000-8000-0000000000c1"}); err != nil {
		t.Fatal(err)
	}
	for _, rem := range r.reminders.ByID {
		if rem.AssignedToMembershipID() != memHeir {
			t.Fatalf("assigned to %s, want the owner", rem.AssignedToMembershipID())
		}
	}
}

// A bulk move to converted or lost is one batch like any other: its events name the call.
func TestBulkStage_ConvertedAndLostEventsNameTheBatch(t *testing.T) {
	t.Parallel()
	r := newBulkRig()
	a, b := seedLead(t, r.leads), seedLead(t, r.leads)
	conv, err := r.stage.Handle(t.Context(), command.BulkChangeStageCommand{BulkLeadsSelection: r.sel(a), Stage: crmlead.StageConverted})
	if err != nil {
		t.Fatal(err)
	}
	lost, err := r.stage.Handle(t.Context(), command.BulkChangeStageCommand{BulkLeadsSelection: r.sel(b), Stage: crmlead.StageLost, LostReason: "bought elsewhere"})
	if err != nil {
		t.Fatal(err)
	}
	var cb, lb string
	for _, e := range r.leads.EmittedEventsByLead[a] {
		if c, ok := e.(crmlead.ConvertedEvent); ok {
			cb = c.BatchID
		}
	}
	for _, e := range r.leads.EmittedEventsByLead[b] {
		if c, ok := e.(crmlead.LostEvent); ok {
			lb = c.BatchID
		}
	}
	if cb != conv.BatchID || lb != lost.BatchID || cb == "" || lb == "" {
		t.Fatalf("converted event batch %q (call %q), lost event batch %q (call %q)", cb, conv.BatchID, lb, lost.BatchID)
	}
}
