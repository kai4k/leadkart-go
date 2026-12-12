package command_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

// payablesRig is the opening_payables kind over fakes: a company with two suppliers an earlier import
// landed, S30 on 30-day terms and S0 on none.
type payablesRig struct {
	w      *world
	h      command.ImportOpeningPayableRowsHandler
	held   *fakeHeldRows
	events *fakeEnqueuer
	s30    supplier.ID
	s0     supplier.ID
}

func newPayablesRig(t *testing.T) *payablesRig {
	t.Helper()
	w := newWorld(t)
	r := &payablesRig{w: w, held: &fakeHeldRows{rows: map[uuid.UUID]bulkimport.HeldRowView{}}, events: &fakeEnqueuer{}}
	r.s0 = w.importedUnderKey("S0")
	r.s30 = supplier.ID(newID())
	s, err := supplier.NewImported(supplier.NewInput{ID: r.s30, TenantID: w.tenantID, Actor: w.actor, Now: fixedNow,
		Details: supplier.Details{Name: "Thirty Days", Kind: supplier.KindPacking, StateCode: "27", PaymentTermsDays: 30}},
		bulkimport.Origin{ImportID: uuid.New(), SourceKey: "S30"})
	require.NoError(t, err)
	require.NoError(t, w.suppliers.AddMany(t.Context(), w.tenantID, []*supplier.Supplier{s}))
	r.h = command.NewImportOpeningPayableRowsHandler(w.uow, w.openings, w.suppliers, r.held, r.events, clock,
		func() openingpayable.ID { return openingpayable.ID(newID()) }, uuid.New)
	return r
}

type payableOption func(*command.ImportOpeningPayableRow)

// payable is a bill row of the supplier keyed party, open for 1,500.00 rupees, dated 2026-10-01.
func payable(key, party string, opts ...payableOption) command.ImportOpeningPayableRow {
	r := command.ImportOpeningPayableRow{Key: key, PartyKey: party, BillNumber: "INV-" + key, BillDate: "2026-10-01", OpenAmount: "1500.00"}
	for _, o := range opts {
		o(&r)
	}
	return r
}

func billDateOf(d string) payableOption {
	return func(r *command.ImportOpeningPayableRow) { r.BillDate = d }
}
func dueDateOf(d string) payableOption {
	return func(r *command.ImportOpeningPayableRow) { r.DueDate = d }
}
func billNumber(n string) payableOption {
	return func(r *command.ImportOpeningPayableRow) { r.BillNumber = n }
}
func entry(e string) payableOption { return func(r *command.ImportOpeningPayableRow) { r.Entry = e } }

func (r *payablesRig) cmd(req bulkimport.LandingRequest[command.ImportOpeningPayableRow]) command.ImportOpeningPayableRowsCommand {
	return command.ImportOpeningPayableRowsCommand{TenantID: r.w.tenantID,
		Actor:   bulkimport.Actor{MembershipID: uuid.MustParse(string(r.w.actor))},
		Request: req, CommandID: uuid.New()}
}

func (r *payablesRig) land(t *testing.T, imp uuid.UUID, dryRun bool, rs ...command.ImportOpeningPayableRow) bulkimport.LandingResult {
	t.Helper()
	res, err := r.h.Handle(t.Context(), r.cmd(bulkimport.LandingRequest[command.ImportOpeningPayableRow]{
		DryRun: dryRun, ImportID: imp, FileName: "bills.xlsx", LastChunk: true, Rows: rs}))
	require.NoError(t, err)
	return res
}

func (r *payablesRig) lastChunk(t *testing.T) integrationevents.OpeningPayablesImportedV1 {
	t.Helper()
	require.NotEmpty(t, r.events.events)
	ev, ok := r.events.events[len(r.events.events)-1].(integrationevents.OpeningPayablesImportedV1)
	require.True(t, ok)
	return ev
}

func (r *payablesRig) stored(t *testing.T, id string) *openingpayable.OpeningPayable {
	t.Helper()
	p, err := r.w.openings.GetByID(t.Context(), r.w.tenantID, openingpayable.ID(id))
	require.NoError(t, err)
	return p
}

// A row whose supplier no landed supplier carries waits for it: to fix with waiting_for naming the key,
// held with the row on the chunk event; nothing is posted.
func TestImportOpeningPayables_WaitsForAMissingSupplier(t *testing.T) {
	t.Parallel()
	r := newPayablesRig(t)
	res := r.land(t, uuid.New(), false, payable("B1", "NOBODY"), payable("B2", "S30"))
	require.Equal(t, []bulkimport.State{"to_fix", "created"}, states(res))
	reason := res.Rows[0].Reasons[0]
	require.Equal(t, bulkimport.CodeWaitingFor, reason.Code)
	require.Equal(t, "party_key", reason.Field)
	require.Equal(t, &bulkimport.Ref{Kind: bulkimport.KindSuppliers, SourceKey: "NOBODY"}, reason.Ref)

	ev := r.lastChunk(t)
	require.Len(t, ev.Holds, 1)
	require.Equal(t, "B1", ev.Holds[0].SourceKey)
	require.Equal(t, reason.Ref, ev.Holds[0].WaitingFor)
	require.Len(t, r.w.openings.Store, 1, "only the row that linked is posted")
}

// A dry run takes a supplier of an earlier sheet to have landed (assume_keys): nothing is read or posted.
func TestImportOpeningPayables_DryRunAssumesTheSuppliersOfEarlierSheets(t *testing.T) {
	t.Parallel()
	r := newPayablesRig(t)
	res, err := r.h.Handle(t.Context(), r.cmd(bulkimport.LandingRequest[command.ImportOpeningPayableRow]{DryRun: true, ImportID: uuid.New(),
		Rows:       []command.ImportOpeningPayableRow{payable("B1", "LATER")},
		AssumeKeys: map[bulkimport.Kind][]string{bulkimport.KindSuppliers: {"LATER"}}}))
	require.NoError(t, err)
	require.Equal(t, []bulkimport.State{"created"}, states(res))
	require.Empty(t, r.w.openings.Store)
	require.Empty(t, r.events.events)
}

// An entry's natural key (a bill: supplier, number, date; a difference: supplier) is posted once: a row
// of another key whose natural key an entry holds, or an earlier row of the chunk takes, is to fix.
func TestImportOpeningPayables_NaturalKeyClashIsToFix(t *testing.T) {
	t.Parallel()
	r := newPayablesRig(t)
	first := r.land(t, uuid.New(), false, payable("B1", "S30"))
	require.Equal(t, []bulkimport.State{"created"}, states(first))

	same := func(key string) command.ImportOpeningPayableRow { return payable(key, "S30", billNumber("INV-B1")) }
	res := r.land(t, uuid.New(), false, same("B2"), payable("B3", "S0", billNumber("INV-X")), payable("B4", "S0", billNumber("INV-X")),
		payable("D1", "S0", entry("Opening difference"), billNumber("")), payable("D2", "S0", entry("opening-difference"), billNumber("")))
	require.Equal(t, []bulkimport.State{"to_fix", "created", "to_fix", "created", "to_fix"}, states(res))

	posted := res.Rows[0].Reasons[0]
	require.Equal(t, bulkimport.CodeClashesWith, posted.Code)
	require.Equal(t, "bill_number", posted.Field)
	require.Equal(t, first.Rows[0].ID, posted.RecordID, "names the entry that holds the key")

	inChunk := res.Rows[2].Reasons[0]
	require.Equal(t, bulkimport.CodeClashesWith, inChunk.Code)
	require.Equal(t, &bulkimport.Ref{Kind: bulkimport.KindOpeningPayables, SourceKey: "B3"}, inChunk.Ref)
	require.Equal(t, res.Rows[1].ID, inChunk.RecordID, "and the record the earlier row posted")

	diff := res.Rows[4].Reasons[0]
	require.Equal(t, "entry", diff.Field, "a supplier has one difference")
	require.Equal(t, res.Rows[3].ID, diff.RecordID)
}

// A missing due date is the bill date plus the supplier's payment terms; one the row gives is kept.
func TestImportOpeningPayables_DueDateFromSupplierTerms(t *testing.T) {
	t.Parallel()
	r := newPayablesRig(t)
	res := r.land(t, uuid.New(), false, payable("B1", "S30"), payable("B2", "S30", dueDateOf("2026-10-05")), payable("B3", "S0"))
	require.Equal(t, []bulkimport.State{"created", "created", "created"}, states(res))
	require.Equal(t, "2026-10-31", r.stored(t, res.Rows[0].ID).DueOn().Format("2006-01-02"))
	require.Equal(t, 30, r.stored(t, res.Rows[0].ID).TermsDays())
	require.Equal(t, "2026-10-05", r.stored(t, res.Rows[1].ID).DueOn().Format("2006-01-02"))
	require.Equal(t, "2026-10-01", r.stored(t, res.Rows[2].ID).DueOn().Format("2006-01-02"), "no terms: due on the bill date")
}

// The old books hold no bill from the future: a bill date after the company's business day is invalid.
func TestImportOpeningPayables_FutureBillDateIsInvalid(t *testing.T) {
	t.Parallel()
	r := newPayablesRig(t)
	res := r.land(t, uuid.New(), false, payable("B1", "S30", billDateOf("2026-12-01")), payable("B2", "S30", billDateOf("2026-11-30")))
	require.Equal(t, []bulkimport.State{"to_fix", "created"}, states(res))
	require.Equal(t, bulkimport.Reason{Code: bulkimport.CodeInvalid, Field: "bill_date"}, res.Rows[0].Reasons[0])
}

// The row rules: every value the entry needs is a reason; the bill amount, information only, is dropped.
func TestImportOpeningPayables_RowRules(t *testing.T) {
	t.Parallel()
	r := newPayablesRig(t)
	n := 0
	bad := func(o payableOption) command.ImportOpeningPayableRow {
		n++
		return payable(fmt.Sprintf("X%d", n), "S30", o)
	}
	res := r.land(t, uuid.New(), true,
		bad(billNumber("")),
		bad(entry("Credit")),
		bad(dueDateOf("2026-09-01")),
		bad(func(r *command.ImportOpeningPayableRow) { r.OpenAmount = "" }),
		bad(func(r *command.ImportOpeningPayableRow) { r.OpenAmount = "0" }),
		bad(func(r *command.ImportOpeningPayableRow) { r.PartyKey = "" }),
		bad(func(r *command.ImportOpeningPayableRow) { r.BillAmount = "lots" }),
		bad(func(r *command.ImportOpeningPayableRow) { r.OpenAmount = "-400.50" }))
	got := make([]string, len(res.Rows))
	for i, l := range res.Rows {
		got[i] = string(l.State)
		if len(l.Reasons) > 0 {
			got[i] += ":" + l.Reasons[0].Code + ":" + l.Reasons[0].Field
		}
	}
	require.Equal(t, []string{
		"to_fix:required:bill_number", "to_fix:invalid:entry", "to_fix:invalid:due_date", "to_fix:required:open_amount",
		"to_fix:invalid:open_amount", "to_fix:required:party_key", "created", "created"}, got)
	require.Len(t, res.Rows[6].Notes, 1, "a bill amount that is no money is dropped with a note")
}

// A landed row carries its import and key (the record is its own claim); the chunk event claims it, names
// the entries and feeds the inbox; the same key again is already there.
func TestImportOpeningPayables_LandsUnderItsKey(t *testing.T) {
	t.Parallel()
	r := newPayablesRig(t)
	imp := uuid.New()
	res := r.land(t, imp, false, payable("B1", "S30"), payable("B2", "S0", entry("Opening difference"), billNumber("")))
	require.Equal(t, []bulkimport.State{"created", "created"}, states(res))
	p := r.stored(t, res.Rows[0].ID)
	require.Equal(t, bulkimport.Origin{ImportID: imp, SourceKey: "B1"}, *p.Origin())
	require.Equal(t, int64(150000), p.OpenPaise())
	require.Equal(t, r.s30.String(), p.SupplierID())

	ev := r.lastChunk(t)
	require.Equal(t, bulkimport.KindOpeningPayables, ev.Kind)
	require.Equal(t, 2, ev.Created)
	require.Equal(t, []bulkimport.Claim{{SourceKey: "B1", RecordID: res.Rows[0].ID}, {SourceKey: "B2", RecordID: res.Rows[1].ID}}, ev.Claims)
	require.Len(t, ev.PayableIDs, 2)

	again := r.land(t, uuid.New(), false, payable("B1", "S30"))
	require.Equal(t, []bulkimport.State{"already_there"}, states(again))
	require.Equal(t, res.Rows[0].ID, again.Rows[0].ID)
	require.Len(t, r.w.openings.Store, 2)
}

// A commit without a command id is refused before anything is read.
func TestImportOpeningPayables_CommitNeedsACommandID(t *testing.T) {
	t.Parallel()
	r := newPayablesRig(t)
	cmd := r.cmd(bulkimport.LandingRequest[command.ImportOpeningPayableRow]{ImportID: uuid.New(), Rows: []command.ImportOpeningPayableRow{payable("B1", "S30")}})
	cmd.CommandID = uuid.Nil
	_, err := r.h.Handle(t.Context(), cmd)
	require.ErrorIs(t, err, bulkimport.ErrCommandIDRequired)
	require.Empty(t, r.w.openings.Store)
}

// holdRow puts a row in the fake inbox, open at version 3, held by import imp.
func (r *payablesRig) holdRow(imp uuid.UUID, row command.ImportOpeningPayableRow) bulkimport.RowRef {
	payload, err := json.Marshal(row)
	require.NoError(r.w.t, err)
	id := uuid.New()
	r.held.rows[id] = bulkimport.HeldRowView{RowID: id, ImportID: imp, Kind: bulkimport.KindOpeningPayables, SourceKey: row.Key,
		Payload: payload, Version: 3, Open: true}
	return bulkimport.RowRef{RowID: id, Version: 3}
}

// A retry lands the held rows under the import that held them; the row whose supplier landed since is no
// longer waiting; its event names the retried rows.
func TestImportOpeningPayables_RetryLandsUnderTheHeldImport(t *testing.T) {
	t.Parallel()
	r := newPayablesRig(t)
	imp := uuid.New()
	fixed := r.holdRow(imp, payable("R1", "S30"))
	waiting := r.holdRow(imp, payable("R2", "NOBODY"))
	res, err := r.h.Handle(t.Context(), command.ImportOpeningPayableRowsCommand{TenantID: r.w.tenantID,
		Actor: bulkimport.Actor{MembershipID: uuid.MustParse(string(r.w.actor))}, CommandID: uuid.New(),
		Retry: &bulkimport.RetryOf{Rows: []bulkimport.RowRef{fixed, waiting}, CascadeKinds: []bulkimport.Kind{bulkimport.KindOpeningPayables}}})
	require.NoError(t, err)
	require.Equal(t, imp, res.ImportID)
	require.Equal(t, []bulkimport.State{"created", "to_fix"}, states(res))
	require.Equal(t, bulkimport.Origin{ImportID: imp, SourceKey: "R1"}, *r.stored(t, res.Rows[0].ID).Origin())
	ev := r.lastChunk(t)
	require.True(t, ev.Retry)
	require.Empty(t, ev.Holds)
	require.Len(t, ev.Retried, 2)
	require.Equal(t, &bulkimport.Ref{Kind: bulkimport.KindSuppliers, SourceKey: "NOBODY"}, ev.Retried[1].WaitingFor)
}

// A key an earlier chunk of the SAME import landed is a repeat inside the workbook (ADR 0081 rule 2): the
// second row is held as duplicate_in_workbook, not skipped as already there.
func TestImportOpeningPayables_AKeyAnEarlierChunkOfTheImportLandedIsADuplicate(t *testing.T) {
	t.Parallel()
	r := newPayablesRig(t)
	imp := uuid.New()
	first := r.land(t, imp, false, payable("B1", "S30"))
	require.Equal(t, []bulkimport.State{"created"}, states(first))
	second := r.land(t, imp, false, payable("B1", "S30", billNumber("INV-OTHER")))
	require.Equal(t, []bulkimport.State{"to_fix"}, states(second))
	require.Equal(t, bulkimport.CodeDuplicateInWorkbook, second.Rows[0].Reasons[0].Code)
	require.Len(t, r.w.openings.Store, 1)
}
