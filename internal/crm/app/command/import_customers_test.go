package command_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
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
	held   heldRows
	leads  *crmleadtest.FakeRepository
	events *chunkLog
	h      command.ImportCustomersHandler
	actor  bulkimport.Actor
}

func newImportRig() *importRig {
	r := &importRig{held: heldRows{}, leads: crmleadtest.NewFakeRepository(), events: &chunkLog{}, actor: bulkimport.Actor{MembershipID: uuid.New()}}
	r.h = command.NewImportCustomersHandler(crmleadtest.InlineTenantUoW{}, r.leads, r.leads, r.held, r.events,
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
	require.Equal(t, []bulkimport.State{bulkimport.StateIncomplete, bulkimport.StateIncomplete}, states(res)) // lane OW: nobody owns them

	l, err := r.leads.GetByID(t.Context(), importTenant, crmlead.ID(res.Rows[0].ID))
	require.NoError(t, err)
	require.Equal(t, crmlead.StageConverted, l.Stage())
	require.Equal(t, crmlead.SourceImported, l.Source())
	require.Equal(t, bulkimport.Origin{ImportID: imp, SourceKey: "C1"}, *l.Origin())
	require.Equal(t, r.actor.MembershipID.String(), l.CreatedByMembershipID())
	require.Equal(t, []string{"phone", "pincode", "address", "state_code", "owner"}, gapFields(res.Rows[1]))

	require.Len(t, r.events.events, 1)
	ev, ok := r.events.events[0].(integrationevents.CustomersImportedV1)
	require.True(t, ok)
	require.Len(t, ev.LeadIDs, 2)
	require.Equal(t, imp, ev.ImportID)
	require.Equal(t, 2, ev.Created) // Created counts the incomplete row too
	require.Equal(t, 2, ev.Incomplete)
}

func gapFields(l bulkimport.Landed) []string {
	out := make([]string, 0, len(l.MissingFields))
	for _, g := range l.MissingFields {
		out = append(out, g.Field)
	}
	return out
}

// phoneShared is the note of a row whose phone another customer keeps: the phone as the file had it, and
// the row (ref) or, without one, the record that keeps it.
func phoneShared(original string, ref *completeness.NoteRef, recordID string) completeness.Note {
	return completeness.Note{Field: "phone", Code: "phone_shared_blanked", Original: original, Ref: ref, RecordID: recordID}
}

// One phone is one customer, but an import never holds a row only for its phone (owner, 2026-12-14): the
// first to claim it keeps it, an existing lead first; a later row lands without it, incomplete, and its note
// names who kept it (the workbook row where there is one, else the record). The dry run answers the same.
func TestImportCustomers_ASharedPhoneLandsBlanked(t *testing.T) {
	t.Parallel()
	for _, dry := range []bool{true, false} {
		r := newImportRig()
		holder, err := crmlead.NewManual(crmlead.ID(uuid.NewString()), importTenant,
			crmlead.Profile{ContactName: "Holder", PhoneE164: "+919829012345", Pincode: "302001"}, uuid.NewString(), importAt)
		require.NoError(t, err)
		require.NoError(t, r.leads.Add(t.Context(), holder))

		res := r.chunk(t, uuid.New(), dry, nil,
			command.ImportCustomerRow{Key: "C1", Name: "Sharma Medicals", Phone: "9829012345"},
			command.ImportCustomerRow{Key: "C2", Name: "Gupta Pharma", Phone: "9829055555"},
			command.ImportCustomerRow{Key: "C3", Name: "Twin Pharma", Phone: "98290 55555"})
		require.Equal(t, []bulkimport.State{bulkimport.StateIncomplete, bulkimport.StateIncomplete, bulkimport.StateIncomplete}, states(res), "dry run %v", dry)
		require.Equal(t, []completeness.Note{phoneShared("9829012345", nil, holder.ID().String())}, res.Rows[0].Notes, "an existing customer keeps it")
		require.Empty(t, res.Rows[1].Notes)
		require.Equal(t, []completeness.Note{phoneShared("98290 55555", &completeness.NoteRef{Kind: "customers", SourceKey: "C2"}, "")},
			res.Rows[2].Notes, "the first row of the workbook keeps it")
		for _, i := range []int{0, 2} {
			require.Empty(t, res.Rows[i].Reasons)
			require.Contains(t, gapFields(res.Rows[i]), "phone")
			require.Empty(t, res.Rows[i].Takes, "a blanked row takes no phone")
		}
		if dry {
			require.Len(t, r.leads.ByID, 1, "a dry run writes nothing")
			continue
		}
		require.Len(t, r.leads.ByID, 4, "every row landed")
		for _, i := range []int{0, 2} {
			l, err := r.leads.GetByID(t.Context(), importTenant, crmlead.ID(res.Rows[i].ID))
			require.NoError(t, err)
			require.Empty(t, l.Profile().PhoneE164, "landed without the phone")
		}
		ev := r.events.events[0].(integrationevents.CustomersImportedV1)
		require.Empty(t, ev.Holds, "nothing held for a phone")
	}
}

// A row with another blocking reason stays to fix as before; its phone changes nothing.
func TestImportCustomers_ARowToFixForAnotherReasonStaysToFix(t *testing.T) {
	t.Parallel()
	r := newImportRig()
	res := r.commit(t, uuid.New(),
		command.ImportCustomerRow{Key: "C1", Name: "Sharma Medicals", Phone: "9829012345"},
		command.ImportCustomerRow{Key: "C2", Phone: "9829012345"})
	require.Equal(t, []bulkimport.State{bulkimport.StateIncomplete, bulkimport.StateToFix}, states(res))
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeRequired, Field: "name"}}, res.Rows[1].Reasons)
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

// A key repeated in a later chunk of the SAME import is a repeat in the workbook; the same key under another
// import is a key already there.
func TestImportCustomers_AKeyRepeatedInALaterChunkOfOneImport(t *testing.T) {
	t.Parallel()
	r := newImportRig()
	imp := uuid.New()
	first := r.commit(t, imp, command.ImportCustomerRow{Key: "C9", Name: "A"})
	require.Equal(t, []bulkimport.State{bulkimport.StateIncomplete}, states(first))

	second := r.commit(t, imp, command.ImportCustomerRow{Key: "C9", Name: "A again"})
	require.Equal(t, []bulkimport.State{bulkimport.StateToFix}, states(second))
	require.Equal(t, bulkimport.CodeDuplicateInWorkbook, second.Rows[0].Reasons[0].Code)

	other := r.commit(t, uuid.New(), command.ImportCustomerRow{Key: "C9", Name: "A"})
	require.Equal(t, []bulkimport.State{bulkimport.StateAlreadyThere}, states(other))
	require.Equal(t, first.Rows[0].ID, other.Rows[0].ID)
}

func (r *importRig) hold(kind bulkimport.Kind, imp uuid.UUID, row command.ImportCustomerRow, version int64, open bool) bulkimport.RowRef {
	payload, err := json.Marshal(row)
	if err != nil {
		panic(err)
	}
	id := uuid.New()
	r.held[id] = bulkimport.HeldRowView{RowID: id, ImportID: imp, Kind: kind, Payload: payload, Version: version, Open: open}
	return bulkimport.RowRef{RowID: id, Version: version}
}

func (r *importRig) retry(t *testing.T, refs ...bulkimport.RowRef) (bulkimport.LandingResult, error) {
	t.Helper()
	return r.h.Handle(t.Context(), command.ImportCustomersCommand{TenantID: importTenant, Actor: r.actor, CommandID: uuid.New(),
		Retry: &bulkimport.RetryOf{Rows: refs}})
}

// The route's strict retry: a held row whose phone is now free lands under the held row's own import and the
// event names it as retried; a row that is closed, moved or missing refuses the retry and writes nothing.
func TestImportCustomers_RetryOfAHeldRowLandsUnderItsImportOrRefuses(t *testing.T) {
	t.Parallel()
	r := newImportRig()
	imp := uuid.New()
	ref := r.hold(bulkimport.KindCustomers, imp, command.ImportCustomerRow{Key: "C5", Name: "Held Co", Phone: "9829012345"}, 2, true)

	res, err := r.retry(t, ref)
	require.NoError(t, err)
	require.Equal(t, imp, res.ImportID, "landed under the held row's import")
	require.Equal(t, []bulkimport.State{bulkimport.StateIncomplete}, states(res))
	require.Len(t, r.leads.ByID, 1)
	ev := r.events.events[0].(integrationevents.CustomersImportedV1)
	require.True(t, ev.Retry)
	require.Equal(t, []bulkimport.RowRef{ref}, rowRefs(ev.Retried))

	closed := r.hold(bulkimport.KindCustomers, imp, command.ImportCustomerRow{Key: "C6", Name: "Closed Co"}, 2, false)
	_, err = r.retry(t, closed)
	require.ErrorIs(t, err, bulkimport.ErrHeldRowClosed)
	moved := r.hold(bulkimport.KindCustomers, imp, command.ImportCustomerRow{Key: "C7", Name: "Moved Co"}, 3, true)
	_, err = r.retry(t, bulkimport.RowRef{RowID: moved.RowID, Version: 2})
	require.ErrorIs(t, err, bulkimport.ErrHeldRowMoved)
	_, err = r.retry(t, bulkimport.RowRef{RowID: uuid.New(), Version: 2})
	require.ErrorIs(t, err, bulkimport.ErrHeldRowNotFound)
	require.Len(t, r.leads.ByID, 1, "the refused retries wrote nothing")
}

func rowRefs(rows []bulkimport.RetriedRow) []bulkimport.RowRef {
	out := make([]bulkimport.RowRef, 0, len(rows))
	for _, r := range rows {
		out = append(out, bulkimport.RowRef{RowID: r.RowID, Version: r.Version})
	}
	return out
}

// chunk lands rows as one chunk of imp (a dry run or a commit) that assumes what earlier chunks took.
func (r *importRig) chunk(t *testing.T, imp uuid.UUID, dry bool, taken map[string]string, rows ...command.ImportCustomerRow) bulkimport.LandingResult {
	t.Helper()
	cmd := command.ImportCustomersCommand{TenantID: importTenant, Actor: r.actor,
		Request: bulkimport.LandingRequest[command.ImportCustomerRow]{DryRun: dry, ImportID: imp, FileName: "c.xlsx", AssumeTaken: taken, Rows: rows}}
	if !dry {
		cmd.CommandID = uuid.New()
	}
	res, err := r.h.Handle(t.Context(), cmd)
	require.NoError(t, err)
	return res
}

// A customer that lands with its phone takes it: the answer names it, so a later chunk of the import can send
// it back. A row without a phone, or whose phone another row kept, takes nothing.
func TestImportCustomers_ALandedCustomerTakesItsPhone(t *testing.T) {
	t.Parallel()
	phone := bulkimport.TakenValue("phone", "+919829012345")
	for _, dry := range []bool{true, false} {
		r := newImportRig()
		res := r.chunk(t, uuid.New(), dry, nil,
			command.ImportCustomerRow{Key: "C1", Name: "Sharma Medicals", Phone: "9829012345"},
			command.ImportCustomerRow{Key: "C2", Name: "Gupta Pharma"},
			command.ImportCustomerRow{Key: "C3", Name: "Twin Pharma", Phone: "98290 12345"})
		require.Equal(t, []string{phone}, res.Rows[0].Takes, "dry run %v", dry)
		require.Empty(t, res.Rows[1].Takes, "no phone")
		require.Empty(t, res.Rows[2].Takes, "the phone went to C1")
	}
}

// A phone an earlier chunk of the import took stays that chunk's row's: the later row lands without it, its
// note naming that row, on the dry run (nothing landed) as on the commit (where that row's lead holds it).
func TestImportCustomers_APhoneAnEarlierChunkTookStaysItsRows(t *testing.T) {
	t.Parallel()
	r := newImportRig()
	imp := uuid.New()
	first := command.ImportCustomerRow{Key: "C1", Name: "Sharma Medicals", Phone: "9829012345"}
	later := []command.ImportCustomerRow{{Key: "C501", Name: "Twin Pharma", Phone: "98290 12345"}, {Key: "C502", Name: "Other Pharma", Phone: "9829099999"}}
	taken := map[string]string{bulkimport.TakenValue("phone", "+919829012345"): "C1"}
	want := []completeness.Note{phoneShared("98290 12345", &completeness.NoteRef{Kind: "customers", SourceKey: "C1"}, "")}

	dry := r.chunk(t, imp, true, taken, later...)
	require.Equal(t, []bulkimport.State{bulkimport.StateIncomplete, bulkimport.StateIncomplete}, states(dry))
	require.Equal(t, want, dry.Rows[0].Notes)
	require.Empty(t, dry.Rows[0].Takes)

	r.chunk(t, imp, false, nil, first)
	res := r.chunk(t, imp, false, taken, later...)
	require.Equal(t, states(dry), states(res))
	require.Equal(t, want, res.Rows[0].Notes, "the dry run and the commit agree")
}

// On a commit the record decides: a phone assume_taken names but no lead holds (the earlier row did not
// land it) is the row's own.
func TestImportCustomers_ACommitKeepsAPhoneNoLeadHolds(t *testing.T) {
	t.Parallel()
	r := newImportRig()
	res := r.chunk(t, uuid.New(), false, map[string]string{bulkimport.TakenValue("phone", "+919829012345"): "C1"},
		command.ImportCustomerRow{Key: "C501", Name: "Twin Pharma", Phone: "9829012345"})
	require.Empty(t, res.Rows[0].Notes)
	require.Equal(t, []string{bulkimport.TakenValue("phone", "+919829012345")}, res.Rows[0].Takes)
}

// A commit names an earlier chunk's row only when the lead that holds the phone is the one THIS import landed
// under that row's key (owner ruling, lane DR fix round 1): a claim against a lead a person added, or one
// another import landed under the same key, is the client's word only, so the note names the lead.
func TestImportCustomers_ACommitNeverTrustsAForgedRow(t *testing.T) {
	t.Parallel()
	phone := bulkimport.TakenValue("phone", "+919829012345")
	row := command.ImportCustomerRow{Key: "C501", Name: "Twin Pharma", Phone: "9829012345"}

	t.Run("a lead a person added", func(t *testing.T) {
		t.Parallel()
		r := newImportRig()
		holder, err := crmlead.NewManual(crmlead.ID(uuid.NewString()), importTenant,
			crmlead.Profile{ContactName: "Holder", PhoneE164: "+919829012345", Pincode: "302001"}, uuid.NewString(), importAt)
		require.NoError(t, err)
		require.NoError(t, r.leads.Add(t.Context(), holder))
		res := r.chunk(t, uuid.New(), false, map[string]string{phone: "C1"}, row)
		require.Equal(t, []completeness.Note{phoneShared("9829012345", nil, holder.ID().String())}, res.Rows[0].Notes)
	})
	t.Run("a lead another import landed under the claimed key", func(t *testing.T) {
		t.Parallel()
		r := newImportRig()
		earlier := r.chunk(t, uuid.New(), false, nil, command.ImportCustomerRow{Key: "C1", Name: "Sharma Medicals", Phone: "9829012345"})
		res := r.chunk(t, uuid.New(), false, map[string]string{phone: "C1"}, row)
		require.Equal(t, []completeness.Note{phoneShared("9829012345", nil, earlier.Rows[0].ID)}, res.Rows[0].Notes)
	})
	t.Run("a key this import landed something else under", func(t *testing.T) {
		t.Parallel()
		r := newImportRig()
		imp := uuid.New()
		holder, err := crmlead.NewManual(crmlead.ID(uuid.NewString()), importTenant,
			crmlead.Profile{ContactName: "Holder", PhoneE164: "+919829012345", Pincode: "302001"}, uuid.NewString(), importAt)
		require.NoError(t, err)
		require.NoError(t, r.leads.Add(t.Context(), holder))
		r.chunk(t, imp, false, nil, command.ImportCustomerRow{Key: "C1", Name: "Sharma Medicals", Phone: "9829099999"})
		res := r.chunk(t, imp, false, map[string]string{phone: "C1"}, row)
		require.Equal(t, []completeness.Note{phoneShared("9829012345", nil, holder.ID().String())}, res.Rows[0].Notes)
	})
}
