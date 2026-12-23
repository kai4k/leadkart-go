package command_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog/calllogtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
)

type followUpsRig struct {
	leads  *crmleadtest.FakeRepository
	calls  *calllogtest.FakeRepository
	events *chunkLog
	actor  bulkimport.Actor
	h      command.ImportFollowUpsHandler
}

func newFollowUpsRig(o owners) *followUpsRig {
	r := &followUpsRig{leads: crmleadtest.NewFakeRepository(), calls: calllogtest.NewFakeRepository(), events: &chunkLog{},
		actor: bulkimport.Actor{MembershipID: uuid.New()}}
	r.h = command.NewImportFollowUpsHandler(crmleadtest.InlineTenantUoW{}, r.calls, r.leads, r.leads, heldRows{}, r.events,
		func() time.Time { return importAt }, func() calllog.ID { return calllog.ID(uuid.NewString()) }, uuid.New).WithMembers(o)
	return r
}

func (r *followUpsRig) land(t *testing.T, rows ...command.ImportFollowUpRow) bulkimport.LandingResult {
	t.Helper()
	res, err := r.h.Handle(t.Context(), command.ImportFollowUpsCommand{TenantID: importTenant, Actor: r.actor, CommandID: uuid.New(),
		Request: bulkimport.LandingRequest[command.ImportFollowUpRow]{ImportID: uuid.New(), FileName: "f.xlsx", LastChunk: true, Rows: rows}})
	require.NoError(t, err)
	return res
}

// A lead the workbook names lands there; a lead nobody imported makes the row wait for it.
func TestImportFollowUps_LinksToTheLeadByKey(t *testing.T) {
	t.Parallel()
	r := newFollowUpsRig(owners{})
	lead := r.keyedLead(t, "L1")

	res := r.land(t,
		command.ImportFollowUpRow{Key: "F1", LeadKey: "L1", Date: "2026-12-01", Outcome: "connected", Notes: "spoke"},
		command.ImportFollowUpRow{Key: "F2", LeadKey: "NOPE", Date: "2026-12-01"})
	require.Equal(t, []bulkimport.State{bulkimport.StateCreated, bulkimport.StateToFix}, states(res))
	require.Equal(t, bulkimport.CodeWaitingFor, res.Rows[1].Reasons[0].Code)
	require.Equal(t, "lead_key", res.Rows[1].Reasons[0].Field)

	calls := r.calls.ForLead(importTenant, lead.ID())
	require.Len(t, calls, 1)
	require.Equal(t, calllog.OutcomeConnected, calls[0].Outcome())
	require.Equal(t, "F1", calls[0].SourceKey())
	require.Equal(t, time.Date(2026, 12, 1, 4, 30, 0, 0, time.UTC), calls[0].LoggedAt(), "a date alone is 10:00 IST")

	ev := r.events.events[len(r.events.events)-1].(integrationevents.FollowUpsImportedV1)
	require.Len(t, ev.CallIDs, 1)
	require.Len(t, ev.Touches, 1)
}

// The same key again is already_there with the first call's id; nothing is written twice.
func TestImportFollowUps_ReplayIsAlreadyThere(t *testing.T) {
	t.Parallel()
	r := newFollowUpsRig(owners{})
	r.keyedLead(t, "L1")
	row := command.ImportFollowUpRow{Key: "F1", LeadKey: "L1", Date: "2026-12-01 15:30"}
	first := r.land(t, row)
	again := r.land(t, row)
	require.Equal(t, []bulkimport.State{bulkimport.StateAlreadyThere}, states(again))
	require.Equal(t, first.Rows[0].ID, again.Rows[0].ID)
	require.Len(t, r.calls.ByID, 1)
}

// Who made the call: a member matched by mobile; nobody matched keeps the file's name; no member and no name is
// the importer; an unknown outcome lands as other with a note; a future date is invalid.
func TestImportFollowUps_ByMatchesOrKeepsTheName(t *testing.T) {
	t.Parallel()
	member := uuid.NewString()
	r := newFollowUpsRig(owners{member: crmlead.OwnerKeys{Mobile: ownMobile, Email: ownEmail}})
	lead := r.keyedLead(t, "L1")

	res := r.land(t,
		command.ImportFollowUpRow{Key: "F1", LeadKey: "L1", Date: "2026-12-01", ByMobile: ownMobile},
		command.ImportFollowUpRow{Key: "F2", LeadKey: "L1", Date: "2026-12-01", ByEmail: faketest.New(t).Email("ghost"), ByName: "Ghost Rep"},
		command.ImportFollowUpRow{Key: "F3", LeadKey: "L1", Date: "2026-12-01", Outcome: "very strange"},
		command.ImportFollowUpRow{Key: "F4", LeadKey: "L1", Date: "2031-01-01"})
	require.Equal(t, []bulkimport.State{bulkimport.StateCreated, bulkimport.StateCreated, bulkimport.StateCreated, bulkimport.StateToFix}, states(res))

	byKey := map[string]*calllog.CallLog{}
	for _, c := range r.calls.ByID {
		byKey[c.SourceKey()] = c
	}
	require.Equal(t, member, byKey["F1"].LoggedByMembershipID())
	require.Equal(t, lead.CreatedByMembershipID(), byKey["F2"].LoggedByMembershipID()) // unmatched: the lead's creator, before the importer
	require.Equal(t, "Ghost Rep", byKey["F2"].ByName())
	require.Equal(t, calllog.OutcomeOther, byKey["F3"].Outcome())
	require.Equal(t, "mapped_to_other", res.Rows[2].Notes[0].Code)
	require.Equal(t, bulkimport.CodeInvalid, res.Rows[3].Reasons[0].Code)
}

// Every catalogue label maps to its outcome, by the comparison key (case, spaces and dashes aside).
func TestImportFollowUps_OutcomeLabelsMap(t *testing.T) {
	t.Parallel()
	r := newFollowUpsRig(owners{})
	r.keyedLead(t, "L1")
	res := r.land(t,
		command.ImportFollowUpRow{Key: "F1", LeadKey: "L1", Date: "2026-12-01", Outcome: "Connected"},
		command.ImportFollowUpRow{Key: "F2", LeadKey: "L1", Date: "2026-12-01", Outcome: "BUSY"},
		command.ImportFollowUpRow{Key: "F3", LeadKey: "L1", Date: "2026-12-01", Outcome: "interested"})
	require.Equal(t, []bulkimport.State{bulkimport.StateCreated, bulkimport.StateCreated, bulkimport.StateCreated}, states(res))
	got := map[string]calllog.Outcome{}
	for _, c := range r.calls.ByID {
		got[c.SourceKey()] = c.Outcome()
	}
	require.Equal(t, map[string]calllog.Outcome{"F1": calllog.OutcomeConnected, "F2": calllog.OutcomeBusy, "F3": calllog.OutcomeInterested}, got)
}

// keyedLead puts a lead the workbook's Leads sheet carried under key into the company.
func (r *followUpsRig) keyedLead(t *testing.T, key string) *crmlead.CrmLead {
	t.Helper()
	lead, err := crmlead.NewImportedLead(crmlead.ID(uuid.NewString()), importTenant, crmlead.Profile{ContactName: "A", Pincode: "302001"},
		bulkimport.Origin{ImportID: uuid.New(), SourceKey: key}, crmlead.ImportedState{Stage: crmlead.StageNew, Temperature: crmlead.TemperatureWarm}, uuid.NewString(), uuid.Nil, importAt)
	require.NoError(t, err)
	require.NoError(t, r.leads.Add(t.Context(), lead))
	return lead
}

// The row member is `date`: it decodes from the wire name, and reads a date, a date and time, or RFC 3339.
func TestImportFollowUps_DateMemberAndFormats(t *testing.T) {
	t.Parallel()
	var row command.ImportFollowUpRow
	require.NoError(t, json.Unmarshal([]byte(`{"source_key":"F1","lead_key":"L1","date":"2026-12-01T10:00:00Z","outcome":"busy"}`), &row))
	require.Equal(t, "2026-12-01T10:00:00Z", row.Date)

	r := newFollowUpsRig(owners{})
	r.keyedLead(t, "L1")
	res := r.land(t, row,
		command.ImportFollowUpRow{Key: "F2", LeadKey: "L1", Date: "2026-12-02"},
		command.ImportFollowUpRow{Key: "F3", LeadKey: "L1", Date: "2026-12-02 11:15"},
		command.ImportFollowUpRow{Key: "F4", LeadKey: "L1", Date: "last tuesday"})
	require.Equal(t, []bulkimport.State{bulkimport.StateCreated, bulkimport.StateCreated, bulkimport.StateCreated, bulkimport.StateToFix}, states(res))
	require.Equal(t, bulkimport.Reason{Code: bulkimport.CodeInvalid, Field: "date"}, res.Rows[3].Reasons[0])
	at := map[string]time.Time{}
	for _, c := range r.calls.ByID {
		at[c.SourceKey()] = c.LoggedAt()
	}
	require.Equal(t, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), at["F1"])
	require.Equal(t, time.Date(2026, 12, 2, 5, 45, 0, 0, time.UTC), at["F3"])
}

// A call dated today is not in the future before 10:00 India time: a date alone is compared by the company's day.
func TestImportFollowUps_ADateAloneForTodayIsNotFutureBeforeTenIST(t *testing.T) {
	t.Parallel()
	early := time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC) // 08:30 IST
	r := newFollowUpsRig(owners{})
	r.h = command.NewImportFollowUpsHandler(crmleadtest.InlineTenantUoW{}, r.calls, r.leads, r.leads, heldRows{}, r.events,
		func() time.Time { return early }, func() calllog.ID { return calllog.ID(uuid.NewString()) }, uuid.New).WithMembers(owners{})
	r.keyedLead(t, "L1")
	res := r.land(t,
		command.ImportFollowUpRow{Key: "F1", LeadKey: "L1", Date: "2026-12-10"},
		command.ImportFollowUpRow{Key: "F2", LeadKey: "L1", Date: "2026-12-11"},
		command.ImportFollowUpRow{Key: "F3", LeadKey: "L1", Date: "2026-12-10 09:00"})
	require.Equal(t, []bulkimport.State{bulkimport.StateCreated, bulkimport.StateToFix, bulkimport.StateToFix}, states(res))
}

// A follow-up's lead_key resolves only among leads: a customer keyed alike does not take the call, the row waits.
func TestImportFollowUps_LeadKeyNeverBindsToACustomer(t *testing.T) {
	t.Parallel()
	r := newFollowUpsRig(owners{})
	cust, err := crmlead.NewImported(crmlead.ID(uuid.NewString()), importTenant, crmlead.Profile{ContactName: "Customer", Pincode: "302001"},
		bulkimport.Origin{ImportID: uuid.New(), SourceKey: "17"}, uuid.NewString(), uuid.Nil, importAt)
	require.NoError(t, err)
	require.NoError(t, r.leads.Add(t.Context(), cust))
	res := r.land(t, command.ImportFollowUpRow{Key: "F1", LeadKey: "17", Date: "2026-12-01"})
	require.Equal(t, []bulkimport.State{bulkimport.StateToFix}, states(res))
	require.Equal(t, bulkimport.CodeWaitingFor, res.Rows[0].Reasons[0].Code)
	require.Empty(t, r.calls.ByID)
	r.keyedLead(t, "17")
	res = r.land(t, command.ImportFollowUpRow{Key: "F2", LeadKey: "17", Date: "2026-12-01"})
	require.Equal(t, []bulkimport.State{bulkimport.StateCreated}, states(res))
}

// Who a call is filed under: the member named, else the lead's owner, else the lead's creator, else the importer;
// a staff import holds a row only when all four are empty.
func TestImportFollowUps_AuthorFallsBackToOwnerCreatorImporter(t *testing.T) {
	t.Parallel()
	r := newFollowUpsRig(owners{})
	r.actor = bulkimport.Actor{OperatorPersonID: uuid.New()} // a LeadKart staff import: no importing member
	r.h = command.NewImportFollowUpsHandler(crmleadtest.InlineTenantUoW{}, r.calls, r.leads, r.leads, heldRows{}, r.events,
		func() time.Time { return importAt }, func() calllog.ID { return calllog.ID(uuid.NewString()) }, uuid.New).WithMembers(owners{})
	creator, owner := uuid.NewString(), uuid.NewString()
	mk := func(key, createdBy string, operator uuid.UUID) *crmlead.CrmLead {
		l, err := crmlead.NewImportedLead(crmlead.ID(uuid.NewString()), importTenant, crmlead.Profile{ContactName: "A"},
			bulkimport.Origin{ImportID: uuid.New(), SourceKey: key}, crmlead.ImportedState{Stage: crmlead.StageNew, Temperature: crmlead.TemperatureWarm}, createdBy, operator, importAt)
		require.NoError(t, err)
		require.NoError(t, r.leads.Add(t.Context(), l))
		return l
	}
	owned := mk("OWNED", creator, uuid.Nil)
	require.NoError(t, r.leads.UpdateByID(t.Context(), importTenant, owned.ID(), func(l *crmlead.CrmLead) (bool, error) {
		return true, l.Assign(owner, creator, "", importAt)
	}))
	mk("MADE", creator, uuid.Nil)
	mk("STAFF", "", uuid.New())

	res := r.land(t,
		command.ImportFollowUpRow{Key: "F1", LeadKey: "OWNED", Date: "2026-12-01", ByName: "Ghost"},
		command.ImportFollowUpRow{Key: "F2", LeadKey: "MADE", Date: "2026-12-01"},
		command.ImportFollowUpRow{Key: "F3", LeadKey: "STAFF", Date: "2026-12-01", ByName: "Ghost"})
	require.Equal(t, []bulkimport.State{bulkimport.StateCreated, bulkimport.StateCreated, bulkimport.StateToFix}, states(res))
	require.Equal(t, bulkimport.Reason{Code: bulkimport.CodeRequired, Field: "by_mobile"}, res.Rows[2].Reasons[0])
	by := map[string]*calllog.CallLog{}
	for _, c := range r.calls.ByID {
		by[c.SourceKey()] = c
	}
	require.Equal(t, owner, by["F1"].LoggedByMembershipID())
	require.Equal(t, "Ghost", by["F1"].ByName(), "the name the file gave stays")
	require.Equal(t, creator, by["F2"].LoggedByMembershipID())
}

// A dry run of a workbook whose leads sheet lands in the same import: the follow-up's lead is only assumed (no id
// yet), so nobody is asked who it is filed under; the call would be filed under the importer, and the row lands.
func TestImportFollowUps_DryRunOverAnAssumedLeadFilesUnderTheImporter(t *testing.T) {
	t.Parallel()
	r := newFollowUpsRig(owners{})
	res, err := r.h.Handle(t.Context(), command.ImportFollowUpsCommand{TenantID: importTenant, Actor: r.actor, CommandID: uuid.New(),
		Request: bulkimport.LandingRequest[command.ImportFollowUpRow]{ImportID: uuid.New(), FileName: "f.xlsx", LastChunk: true, DryRun: true,
			AssumeKeys: map[bulkimport.Kind][]string{bulkimport.KindLeads: {"NEW"}},
			Rows:       []command.ImportFollowUpRow{{Key: "F1", LeadKey: "NEW", Date: "2026-12-01", Outcome: "connected"}}}})
	require.NoError(t, err)
	require.Equal(t, []bulkimport.State{bulkimport.StateCreated}, states(res))
	require.Empty(t, r.calls.ByID, "a dry run writes nothing")
}
