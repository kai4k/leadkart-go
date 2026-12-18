package command_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory/assignmenthistorytest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadnote"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadnote/leadnotetest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder/remindertest"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

type leadsRig struct {
	*importRig
	h command.ImportLeadsHandler
}

func newLeadsRig() *leadsRig {
	r := newImportRig()
	h := command.NewImportLeadsHandler(crmleadtest.InlineTenantUoW{}, r.leads, r.leads, r.held, r.events,
		func() time.Time { return importAt }, func() crmlead.ID { return crmlead.ID(uuid.NewString()) }, uuid.New)
	return &leadsRig{importRig: r, h: h}
}

func (r *leadsRig) chunk(t *testing.T, imp uuid.UUID, dry bool, rows ...command.ImportLeadRow) bulkimport.LandingResult {
	t.Helper()
	cmd := command.ImportLeadsCommand{TenantID: importTenant, Actor: r.actor,
		Request: bulkimport.LandingRequest[command.ImportLeadRow]{DryRun: dry, ImportID: imp, FileName: "l.xlsx", LastChunk: true, Rows: rows}}
	if !dry {
		cmd.CommandID = uuid.New()
	}
	res, err := r.h.Handle(t.Context(), cmd)
	require.NoError(t, err)
	return res
}

// Every verdict of a leads row: a lead lands at its stage and temperature; an unknown stage is to fix; a
// phone a company lead holds, or an earlier row carries, is to fix (clashes_with); a lost row without a
// reason lands with the stand-in and a note; a repeat key is duplicate_in_workbook; an old key already_there.
func TestImportLeads_Verdicts(t *testing.T) {
	t.Parallel()
	r := newLeadsRig()
	holder, err := crmlead.NewManual(crmlead.ID(uuid.NewString()), importTenant,
		crmlead.Profile{ContactName: "Holder", PhoneE164: "+919829012345", Pincode: "302001"}, uuid.NewString(), importAt)
	require.NoError(t, err)
	require.NoError(t, r.leads.Add(t.Context(), holder))
	prior := r.commitLeads(t, uuid.New(), command.ImportLeadRow{Key: "OLD", Name: "Old Lead"})

	res := r.chunk(t, uuid.New(), false,
		command.ImportLeadRow{Key: "L1", Name: "Hot Pharma", Phone: "9829055551", Stage: "Interested", Temperature: "HOT", ProductRanges: "Cardiac; Derma", OrderValue: "Upto 25000"},
		command.ImportLeadRow{Key: "L2", Name: "Bad Stage", Stage: "won"},
		command.ImportLeadRow{Key: "L3", Name: "Held Phone", Phone: "9829012345"},
		command.ImportLeadRow{Key: "L4", Name: "Twin Phone", Phone: "98290 55551"},
		command.ImportLeadRow{Key: "L5", Name: "Gone", Stage: "lost"},
		command.ImportLeadRow{Key: "L1", Name: "Repeat"},
		command.ImportLeadRow{Key: "OLD", Name: "Old Lead"})
	require.Equal(t, []bulkimport.State{bulkimport.StateIncomplete, bulkimport.StateToFix, bulkimport.StateToFix, bulkimport.StateToFix,
		bulkimport.StateIncomplete, bulkimport.StateToFix, bulkimport.StateAlreadyThere}, states(res))

	l, err := r.leads.GetByID(t.Context(), importTenant, crmlead.ID(res.Rows[0].ID))
	require.NoError(t, err)
	require.Equal(t, crmlead.StageInterested, l.Stage())
	require.Equal(t, crmlead.TemperatureHot, l.Temperature())
	require.Equal(t, []string{"Cardiac", "Derma"}, l.Profile().ProductRanges)
	require.Equal(t, crmlead.OrderValueUpto25000, l.Profile().OrderValue)
	require.True(t, l.ConvertedAt().IsZero())

	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeInvalid, Field: "stage"}}, res.Rows[1].Reasons)
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "phone", RecordID: holder.ID().String()}}, res.Rows[2].Reasons)
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "phone", Ref: &bulkimport.Ref{Kind: bulkimport.KindLeads, SourceKey: "L1"}}}, res.Rows[3].Reasons)
	lost, err := r.leads.GetByID(t.Context(), importTenant, crmlead.ID(res.Rows[4].ID))
	require.NoError(t, err)
	require.Equal(t, crmlead.StageLost, lost.Stage())
	require.Equal(t, "Not given (imported)", lost.LostReason())
	require.Equal(t, "lost_reason", res.Rows[4].Notes[0].Field)
	require.Equal(t, "defaulted", res.Rows[4].Notes[0].Code)
	require.Equal(t, bulkimport.CodeDuplicateInWorkbook, res.Rows[5].Reasons[0].Code)
	require.Equal(t, prior.Rows[0].ID, res.Rows[6].ID)

	ev := r.events.events[len(r.events.events)-1].(integrationevents.LeadsImportedV1)
	require.Len(t, ev.LeadIDs, 2)
	require.Len(t, ev.Holds, 4)
}

func (r *leadsRig) commitLeads(t *testing.T, imp uuid.UUID, rows ...command.ImportLeadRow) bulkimport.LandingResult {
	t.Helper()
	return r.chunk(t, imp, false, rows...)
}

// A dry run and the commit that follows answer every row alike (ids and the event aside), and the dry run
// writes nothing.
func TestImportLeads_DryRunAndCommitAnswerAlike(t *testing.T) {
	t.Parallel()
	rows := []command.ImportLeadRow{
		{Key: "L1", Name: "Hot Pharma", Phone: "9829055551", Stage: "negotiation"},
		{Key: "L2", Name: "Twin", Phone: "9829055551"},
		{Key: "L3", Name: "Bad", Temperature: "tepid"},
		{Key: "L4", Name: "Gone", Stage: "lost", LostReason: "bought elsewhere", NextFollowUp: "2027-01-05"},
	}
	r := newLeadsRig()
	imp := uuid.New()
	dry := r.chunk(t, imp, true, rows...)
	require.Empty(t, r.leads.ByID, "a dry run writes nothing")
	commit := r.chunk(t, imp, false, rows...)
	for i := range rows {
		require.Equal(t, dry.Rows[i].State, commit.Rows[i].State, "row %d", i)
		require.Equal(t, dry.Rows[i].Reasons, commit.Rows[i].Reasons, "row %d", i)
		require.Equal(t, dry.Rows[i].Notes, commit.Rows[i].Notes, "row %d", i)
	}
	require.Equal(t, "lead_terminal", commit.Rows[3].Notes[0].Code, "a lost lead takes no follow-up")
}

// ----- the next step: one note, one reminder ---------------------------------

type stepStore struct {
	steps   map[string]command.PendingStep
	cleared []string
}

func (s *stepStore) PendingSteps(_ context.Context, _ tenant.ID, ids []string) ([]command.PendingStep, error) {
	var out []command.PendingStep
	for _, id := range ids {
		if st, ok := s.steps[id]; ok {
			out = append(out, st)
		}
	}
	return out, nil
}

func (s *stepStore) ClearStep(_ context.Context, _ tenant.ID, id string) error {
	delete(s.steps, id)
	s.cleared = append(s.cleared, id)
	return nil
}

type stepsRig struct {
	store     *stepStore
	notes     *leadnotetest.FakeRepository
	reminders *remindertest.FakeRepository
	leads     *crmleadtest.FakeRepository
	h         command.ApplyImportedLeadStepsHandler
}

func newStepsRig() *stepsRig {
	r := &stepsRig{store: &stepStore{steps: map[string]command.PendingStep{}}, notes: leadnotetest.NewFakeRepository(),
		reminders: remindertest.NewFakeRepository(), leads: crmleadtest.NewFakeRepository()}
	create := command.NewCreateReminderHandler(r.leads, r.reminders, crmleadtest.InlineTenantUoW{}, func() time.Time { return importAt }, newTestReminderID)
	r.h = command.NewApplyImportedLeadStepsHandler(r.store, r.notes, create, func() time.Time { return importAt },
		func() leadnote.ID { return leadnote.ID(uuid.NewString()) })
	return r
}

// seed makes a lead and the step its row named.
func (r *stepsRig) seed(t *testing.T, stage crmlead.Stage, owner string, step command.PendingStep) crmlead.ID {
	t.Helper()
	origin, err := bulkimport.NewOrigin(uuid.New(), "L1")
	require.NoError(t, err)
	st := crmlead.ImportedState{Stage: stage, Temperature: crmlead.TemperatureWarm}
	if stage == crmlead.StageLost {
		st.LostReason = "gone"
	}
	l, err := crmlead.NewImportedLead(crmlead.ID(uuid.NewString()), importTenant, crmlead.Profile{ContactName: "Asha"}, origin, st, uuid.NewString(), uuid.Nil, importAt)
	require.NoError(t, err)
	require.NoError(t, r.leads.Add(t.Context(), l))
	step.LeadID, step.Stage, step.Owner, step.ImportID, step.SourceKey = l.ID().String(), string(stage), owner, origin.ImportID, origin.SourceKey
	r.store.steps[step.LeadID] = step
	return l.ID()
}

func (r *stepsRig) apply(t *testing.T, ids ...crmlead.ID) {
	t.Helper()
	us := make([]uuid.UUID, len(ids))
	for i, id := range ids {
		us[i] = uuid.MustParse(id.String())
	}
	require.NoError(t, r.h.Handle(t.Context(), command.ApplyImportedLeadStepsCommand{TenantID: importTenant, LeadIDs: us}))
}

// The next follow-up becomes ONE manual reminder for the lead's owner, filed by the importer; without an owner
// it is the importer's.
func TestImportLeads_NextFollowUpBecomesOneReminderForTheOwner(t *testing.T) {
	t.Parallel()
	due := time.Date(2027, 1, 5, 4, 30, 0, 0, time.UTC)
	importer, owner := uuid.NewString(), uuid.NewString()
	r := newStepsRig()
	owned := r.seed(t, crmlead.StageInterested, owner, command.PendingStep{Importer: importer, FollowUpAt: due})
	unowned := r.seed(t, crmlead.StageNew, "", command.PendingStep{Importer: importer, FollowUpAt: due})
	lost := r.seed(t, crmlead.StageLost, "", command.PendingStep{Importer: importer, FollowUpAt: due})
	r.apply(t, owned, unowned, lost)

	require.Len(t, r.reminders.ByID, 2, "a lost lead takes none")
	for _, rem := range r.reminders.ByID {
		require.Equal(t, reminder.TypeManual, rem.Type())
		require.Equal(t, due, rem.DueAt())
		require.Equal(t, importer, rem.CreatedByMembershipID())
		switch rem.LeadID() {
		case owned:
			require.Equal(t, owner, rem.AssignedToMembershipID())
		case unowned:
			require.Equal(t, importer, rem.AssignedToMembershipID())
		default:
			t.Fatalf("a reminder for %s", rem.LeadID())
		}
	}
	require.ElementsMatch(t, []string{owned.String(), unowned.String(), lost.String()}, r.store.cleared, "every lead forgets its step")
}

// The row's notes become one note on the lead, kept once per import row.
func TestImportLeads_NotesBecomeOneNote(t *testing.T) {
	t.Parallel()
	r := newStepsRig()
	id := r.seed(t, crmlead.StageNew, "", command.PendingStep{Importer: uuid.NewString(), Note: "met at the Jaipur fair"})
	r.apply(t, id)
	require.Len(t, r.notes.Notes, 1)
	require.Equal(t, "met at the Jaipur fair", r.notes.Notes[0].Body())
	require.Equal(t, id, r.notes.Notes[0].LeadID())
}

// Taking the same event in twice writes one note and one reminder: a crash before the lead forgot its step
// leaves it pending, and the redelivery finds both already there.
func TestImportLeads_SubscriberReplayIsIdempotent(t *testing.T) {
	t.Parallel()
	due := time.Date(2027, 1, 5, 4, 30, 0, 0, time.UTC)
	r := newStepsRig()
	step := command.PendingStep{Importer: uuid.NewString(), Note: "call after Diwali", FollowUpAt: due}
	id := r.seed(t, crmlead.StageNew, "", step)
	saved := r.store.steps[id.String()]
	r.apply(t, id)
	r.store.steps[id.String()] = saved // the clear was lost: the event is redelivered
	r.apply(t, id)
	require.Len(t, r.notes.Notes, 1)
	require.Len(t, r.reminders.ByID, 1)
	require.Equal(t, 1, r.notes.Events)
}

// A note is bounded in characters, as its column is: 900 Devanagari characters (2700 bytes) land; 2001 are to
// fix (too_long); neither aborts the chunk.
func TestImportLeads_NoteIsBoundedInCharactersNeverAbortsTheChunk(t *testing.T) {
	t.Parallel()
	r := newLeadsRig()
	res := r.chunk(t, uuid.New(), false,
		command.ImportLeadRow{Key: "N1", Name: "Hindi Note", Notes: strings.Repeat("क", 900)},
		command.ImportLeadRow{Key: "N2", Name: "Long Note", Notes: strings.Repeat("क", 2001)},
		command.ImportLeadRow{Key: "N3", Name: "Plain"})
	require.Equal(t, []bulkimport.State{bulkimport.StateIncomplete, bulkimport.StateToFix, bulkimport.StateIncomplete}, states(res))
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeTooLong, Field: "notes"}}, res.Rows[1].Reasons)
	l, err := r.leads.GetByID(t.Context(), importTenant, crmlead.ID(res.Rows[0].ID))
	require.NoError(t, err)
	require.Equal(t, strings.Repeat("क", 900), l.PendingNote())
}

// Leads and customers are two key spaces: a customer keyed "17" does not make lead "17" already_there.
func TestImportLeads_AKeyACustomerHasIsNotTaken(t *testing.T) {
	t.Parallel()
	r := newLeadsRig()
	cust := r.commit(t, uuid.New(), command.ImportCustomerRow{Key: "17", Name: "Customer Seventeen"})
	require.Equal(t, []bulkimport.State{bulkimport.StateIncomplete}, states(cust))
	res := r.commitLeads(t, uuid.New(), command.ImportLeadRow{Key: "17", Name: "Lead Seventeen"})
	require.Equal(t, []bulkimport.State{bulkimport.StateIncomplete}, states(res))
	require.NotEqual(t, cust.Rows[0].ID, res.Rows[0].ID)
	again := r.commit(t, uuid.New(), command.ImportCustomerRow{Key: "17", Name: "Customer Seventeen"})
	require.Equal(t, []bulkimport.State{bulkimport.StateAlreadyThere}, states(again))
	require.Equal(t, cust.Rows[0].ID, again.Rows[0].ID)
}

// A staff import (no importing member) of a lead whose owner is not a member yet keeps its next step on the lead
// until the owner joins: the answer says so (next_step_waiting_for_owner), on a row with a note or a follow-up only.
func TestImportLeads_StaffImportWithoutOwnerSaysTheStepWaits(t *testing.T) {
	t.Parallel()
	r := newLeadsRig()
	r.h = r.h.WithOwners(owners{}, assignmenthistorytest.NewFakeRepository(), newTestHistoryID)
	r.actor = bulkimport.Actor{OperatorPersonID: uuid.New()}
	res := r.chunk(t, uuid.New(), false,
		command.ImportLeadRow{Key: "S1", Name: "With Note", Notes: "call after Diwali", OwnerMobile: "9829011111"},
		command.ImportLeadRow{Key: "S2", Name: "Plain", OwnerMobile: "9829022222"},
		command.ImportLeadRow{Key: "S3", Name: "Follow Up", NextFollowUp: "2027-01-05"})
	has := func(i int) bool {
		for _, n := range res.Rows[i].Notes {
			if n.Code == "next_step_waiting_for_owner" {
				return true
			}
		}
		return false
	}
	require.True(t, has(0), "a note waits for its owner")
	require.False(t, has(1), "a row with no step says nothing")
	require.True(t, has(2), "a follow-up waits too")
	member := newLeadsRig()
	member.h = member.h.WithOwners(owners{}, assignmenthistorytest.NewFakeRepository(), newTestHistoryID)
	res = member.chunk(t, uuid.New(), false, command.ImportLeadRow{Key: "S1", Name: "With Note", Notes: "x", OwnerMobile: "9829011111"})
	for _, n := range res.Rows[0].Notes {
		require.NotEqual(t, "next_step_waiting_for_owner", n.Code, "a member import files the step itself")
	}
}
