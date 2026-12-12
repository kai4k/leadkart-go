package command_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

const importTenant = tenant.ID("01923400-0000-7000-8000-aaaaaaaa0001")

var importAt = time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)

type chunkLog struct{ events []integrationevents.Event }

func (c *chunkLog) EnqueueInTx(_ context.Context, evs ...integrationevents.Event) error {
	c.events = append(c.events, evs...)
	return nil
}

type heldRows map[uuid.UUID]bulkimport.HeldRowView

func (h heldRows) HeldRow(_ context.Context, _ tenant.ID, id uuid.UUID) (bulkimport.HeldRowView, error) {
	if v, ok := h[id]; ok {
		return v, nil
	}
	return bulkimport.HeldRowView{}, bulkimport.ErrHeldRowNotFound
}

type importRig struct {
	leads  *crmleadtest.FakeRepository
	events *chunkLog
	h      command.ImportCustomersHandler
	actor  bulkimport.Actor
}

func newImportRig() *importRig {
	r := &importRig{leads: crmleadtest.NewFakeRepository(), events: &chunkLog{}, actor: bulkimport.Actor{MembershipID: uuid.New()}}
	r.h = command.NewImportCustomersHandler(crmleadtest.InlineTenantUoW{}, r.leads, r.leads, heldRows{}, r.events,
		func() time.Time { return importAt }, func() crmlead.ID { return crmlead.ID(uuid.NewString()) }, uuid.New)
	return r
}

func (r *importRig) commit(t *testing.T, imp uuid.UUID, rows ...command.ImportCustomerRow) bulkimport.LandingResult {
	t.Helper()
	res, err := r.h.Handle(t.Context(), command.ImportCustomersCommand{TenantID: importTenant, Actor: r.actor, CommandID: uuid.New(),
		Request: bulkimport.LandingRequest[command.ImportCustomerRow]{ImportID: imp, FileName: "c.xlsx", LastChunk: true, Rows: rows}})
	require.NoError(t, err)
	return res
}

func states(res bulkimport.LandingResult) []bulkimport.State {
	out := make([]bulkimport.State, 0, len(res.Rows))
	for _, l := range res.Rows {
		out = append(out, l.State)
	}
	return out
}

// A customer lands as a converted lead of source imported, carrying its import and key; a row missing a
// gap field lands incomplete; the chunk's one event names the leads and the claim.
func TestImportCustomers_LandsConvertedLeadsOfSourceImported(t *testing.T) {
	t.Parallel()
	r := newImportRig()
	imp := uuid.New()
	res := r.commit(t, imp,
		command.ImportCustomerRow{Key: "C1", Name: "Sharma Medicals", Phone: "9829012345", Pincode: "302001", AddressLine1: "Shop 4", State: "Rajasthan"},
		command.ImportCustomerRow{Key: "C2", Name: "Gupta Pharma"})
	require.Equal(t, []bulkimport.State{bulkimport.StateCreated, bulkimport.StateIncomplete}, states(res))

	l, err := r.leads.GetByID(t.Context(), importTenant, crmlead.ID(res.Rows[0].ID))
	require.NoError(t, err)
	require.Equal(t, crmlead.StageConverted, l.Stage())
	require.Equal(t, crmlead.SourceImported, l.Source())
	require.Equal(t, bulkimport.Origin{ImportID: imp, SourceKey: "C1"}, *l.Origin())
	require.Equal(t, r.actor.MembershipID.String(), l.CreatedByMembershipID())
	require.Equal(t, []string{"phone", "pincode", "address", "state_code"}, gapFields(res.Rows[1]))

	require.Len(t, r.events.events, 1)
	ev, ok := r.events.events[0].(integrationevents.CustomersImportedV1)
	require.True(t, ok)
	require.Len(t, ev.LeadIDs, 2)
	require.Equal(t, imp, ev.ImportID)
	require.Equal(t, 2, ev.Created) // Created counts the incomplete row too
	require.Equal(t, 1, ev.Incomplete)
}

func gapFields(l bulkimport.Landed) []string {
	out := make([]string, 0, len(l.MissingFields))
	for _, g := range l.MissingFields {
		out = append(out, g.Field)
	}
	return out
}

// A phone another lead holds is the row's to fix (clashes_with the holder); so is a phone an earlier row
// of the chunk carries (it names that row). The hold reaches the inbox through the chunk event.
func TestImportCustomers_PhoneOfAnotherLeadIsToFix(t *testing.T) {
	t.Parallel()
	r := newImportRig()
	holder, err := crmlead.NewManual(crmlead.ID(uuid.NewString()), importTenant,
		crmlead.Profile{ContactName: "Holder", PhoneE164: "+919829012345", Pincode: "302001"}, uuid.NewString(), importAt)
	require.NoError(t, err)
	require.NoError(t, r.leads.Add(t.Context(), holder))

	res := r.commit(t, uuid.New(),
		command.ImportCustomerRow{Key: "C1", Name: "Sharma Medicals", Phone: "9829012345"},
		command.ImportCustomerRow{Key: "C2", Name: "Gupta Pharma", Phone: "9829055555"},
		command.ImportCustomerRow{Key: "C3", Name: "Twin Pharma", Phone: "98290 55555"})
	require.Equal(t, []bulkimport.State{bulkimport.StateToFix, bulkimport.StateIncomplete, bulkimport.StateToFix}, states(res))
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "phone", RecordID: holder.ID().String()}}, res.Rows[0].Reasons)
	require.Equal(t, bulkimport.Reason{Code: bulkimport.CodeClashesWith, Field: "phone", RecordID: res.Rows[1].ID,
		Ref: &bulkimport.Ref{Kind: bulkimport.KindCustomers, SourceKey: "C2"}}, res.Rows[2].Reasons[0])

	ev := r.events.events[0].(integrationevents.CustomersImportedV1)
	require.Len(t, ev.Holds, 2, "both to-fix rows are held for the inbox")
	require.Len(t, r.leads.ByID, 2, "the holder and the one customer that landed")
}

// The key a lead carries is its claim: a rerun under a new import answers already_there with that lead and
// writes nothing; a repeat inside one import is duplicate_in_workbook.
func TestImportCustomers_AlreadyThereFromTheLeadsOwnKey(t *testing.T) {
	t.Parallel()
	r := newImportRig()
	first := r.commit(t, uuid.New(), command.ImportCustomerRow{Key: "C1", Name: "Sharma Medicals"})

	again := r.commit(t, uuid.New(), command.ImportCustomerRow{Key: "C1", Name: "Sharma Medicals"})
	require.Equal(t, []bulkimport.State{bulkimport.StateAlreadyThere}, states(again))
	require.Equal(t, first.Rows[0].ID, again.Rows[0].ID)
	require.Len(t, r.leads.ByID, 1)

	imp := uuid.New()
	rep := r.commit(t, imp, command.ImportCustomerRow{Key: "C9", Name: "A"}, command.ImportCustomerRow{Key: "C9", Name: "B"})
	require.Equal(t, []bulkimport.State{bulkimport.StateIncomplete, bulkimport.StateToFix}, states(rep))
	require.Equal(t, bulkimport.CodeDuplicateInWorkbook, rep.Rows[1].Reasons[0].Code)
}

func TestNewImportCustomersHandler_PanicsOnNilNow(t *testing.T) {
	t.Parallel()
	leads := crmleadtest.NewFakeRepository()
	require.Panics(t, func() {
		command.NewImportCustomersHandler(crmleadtest.InlineTenantUoW{}, leads, leads, heldRows{}, &chunkLog{}, nil,
			func() crmlead.ID { return "" }, uuid.New)
	})
}
