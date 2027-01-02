package command_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

// payablesRig is the opening_payables kind over fakes: a company with two suppliers an earlier import
// landed, S30 on 30-day terms and S0 on none.
type payablesRig struct {
	w      *world
	h      command.ImportOpeningPayablesHandler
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
	r.h = command.NewImportOpeningPayablesHandler(w.uow, w.money, w.openings, w.bills, w.suppliers, r.held, r.events, clock,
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
		"incomplete", "to_fix:invalid:entry", "to_fix:invalid:due_date", "to_fix:required:open_amount",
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

func openAmount(a string) payableOption {
	return func(r *command.ImportOpeningPayableRow) { r.OpenAmount = a }
}
func billAmountOf(a string) payableOption {
	return func(r *command.ImportOpeningPayableRow) { r.BillAmount = a }
}

// anOnAccount is an on-account payment to supplier S30: money the company paid that the old books never
// set against a bill (MARG's `*` bill, invoice type O; owner 2026-12-14).
func anOnAccount(key string, opts ...payableOption) command.ImportOpeningPayableRow {
	return payable(key, "S30", append([]payableOption{entry("On-account payment"), billNumber("PMT-" + key), openAmount("-1500.00")}, opts...)...)
}

// An on-account payment lands as a credit on the supplier's account, never a bill: due on its own date, no
// terms. Its voucher number is optional; one without takes no unique value.
func TestImportOpeningPayables_AnOnAccountPaymentLandsAsACredit(t *testing.T) {
	t.Parallel()
	r := newPayablesRig(t)
	res := r.land(t, uuid.New(), false, anOnAccount("A1"), anOnAccount("A2", billNumber("")), anOnAccount("A3", billNumber(""), entry("on account payment")))
	require.Equal(t, []bulkimport.State{"created", "created", "created"}, states(res), "%+v", res.Rows)
	p := r.stored(t, res.Rows[0].ID)
	require.Equal(t, openingpayable.KindOnAccount, p.Kind())
	require.Equal(t, "PMT-A1", p.Number())
	require.Equal(t, int64(-150000), p.OpenPaise())
	require.Equal(t, p.BillDate(), p.DueOn())
	require.Zero(t, p.TermsDays())
	require.Len(t, res.Rows[0].Takes, 1)
	require.Empty(t, res.Rows[1].Takes, "without a number only its source key protects it")
	require.Empty(t, r.stored(t, res.Rows[2].ID).Number())
}

func TestImportOpeningPayables_OnAccountRowRules(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		row  command.ImportOpeningPayableRow
		want []bulkimport.Reason
	}{
		"a customer's entry on a supplier's row": {anOnAccount("R", entry("On-account receipt")), []bulkimport.Reason{{Code: "invalid", Field: "entry"}}},
		"a zero amount":                          {anOnAccount("R", openAmount("0")), []bulkimport.Reason{{Code: "invalid", Field: "open_amount"}}},
		"a positive amount":                      {anOnAccount("R", openAmount("100")), []bulkimport.Reason{{Code: "invalid", Field: "open_amount"}}},
		"no amount":                              {anOnAccount("R", openAmount("")), []bulkimport.Reason{{Code: "required", Field: "open_amount"}}},
		"no date":                                {anOnAccount("R", billDateOf("")), []bulkimport.Reason{{Code: "required", Field: "bill_date"}}},
		"a date after the business day":          {anOnAccount("R", billDateOf("2026-12-01")), []bulkimport.Reason{{Code: "invalid", Field: "bill_date"}}},
		"a number over 100":                      {anOnAccount("R", billNumber(fmt.Sprintf("%0101d", 9))), []bulkimport.Reason{{Code: "too_long", Field: "bill_number"}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPayablesRig(t)
			res := r.land(t, uuid.New(), false, tc.row)
			require.Equal(t, bulkimport.StateToFix, res.Rows[0].State)
			require.Equal(t, tc.want, res.Rows[0].Reasons)
			require.Empty(t, r.w.openings.Store)
		})
	}
}

// An on-account payment has no due date and no bill amount: a value given is dropped with a note, and the
// row still lands.
func TestImportOpeningPayables_AnOnAccountPaymentDropsItsDueDateAndBillAmount(t *testing.T) {
	t.Parallel()
	r := newPayablesRig(t)
	res := r.land(t, uuid.New(), false, anOnAccount("A1", dueDateOf("2026-11-01"), billAmountOf("500")),
		anOnAccount("A2", dueDateOf("soon"), billAmountOf("lots")))
	require.Equal(t, []bulkimport.State{"created", "created"}, states(res), "%+v", res.Rows)
	require.Equal(t, []completeness.Note{{Field: "due_date", Code: "not_applicable", Original: "2026-11-01"},
		{Field: "bill_amount", Code: "not_applicable", Original: "500"}}, res.Rows[0].Notes)
	require.Equal(t, []completeness.Note{{Field: "due_date", Code: "not_applicable", Original: "soon"},
		{Field: "bill_amount", Code: "not_applicable", Original: "lots"}}, res.Rows[1].Notes)
	p := r.stored(t, res.Rows[0].ID)
	require.Equal(t, p.BillDate(), p.DueOn())
	require.Nil(t, p.BillAmountPaise())
}

// An on-account payment with a number is posted once per (supplier, number, date), as a bill is; one
// without a number never clashes, and a bill of the same number and date is another entry.
func TestImportOpeningPayables_AnOnAccountPaymentIsPostedOnce(t *testing.T) {
	t.Parallel()
	r := newPayablesRig(t)
	imp := uuid.New()
	ref := &bulkimport.Ref{Kind: bulkimport.KindOpeningPayables, SourceKey: "A1"}

	// A repeat across chunks in the dry run: the later chunk names the earlier chunk's row through
	// assume_taken, as it does for a bill (lane OA review M-4), and nothing is posted.
	first := r.land(t, imp, true, anOnAccount("A1"))
	require.Len(t, first.Rows[0].Takes, 1)
	dry, err := r.h.Handle(t.Context(), r.cmd(bulkimport.LandingRequest[command.ImportOpeningPayableRow]{DryRun: true, ImportID: imp,
		Rows: []command.ImportOpeningPayableRow{anOnAccount("A1#2", billNumber("PMT-A1"))}, AssumeTaken: map[string]string{first.Rows[0].Takes[0]: "A1"}}))
	require.NoError(t, err)
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "bill_number", Ref: ref}}, dry.Rows[0].Reasons)
	require.Empty(t, r.w.openings.Store)

	res := r.land(t, imp, false, anOnAccount("A1"), anOnAccount("A1#2", billNumber("PMT-A1")), anOnAccount("N1", billNumber("")),
		anOnAccount("N2", billNumber("")), payable("B1", "S30", billNumber("PMT-A1")))
	require.Equal(t, []bulkimport.State{"created", "to_fix", "created", "created", "created"}, states(res), "%+v", res.Rows)
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "bill_number", RecordID: res.Rows[0].ID,
		Ref: ref}}, res.Rows[1].Reasons)

	again := r.land(t, uuid.New(), false, anOnAccount("A1-v2", billNumber("PMT-A1")), anOnAccount("N3", billNumber("")))
	require.Equal(t, []bulkimport.State{"to_fix", "created"}, states(again))
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "bill_number", RecordID: res.Rows[0].ID}}, again.Rows[0].Reasons)
	require.Len(t, r.w.openings.Store, 5)

	// A repeat across chunks of this import: the commit names the record this import posted, and its row.
	later, err := r.h.Handle(t.Context(), r.cmd(bulkimport.LandingRequest[command.ImportOpeningPayableRow]{ImportID: imp,
		Rows: []command.ImportOpeningPayableRow{anOnAccount("A1#3", billNumber("PMT-A1"))}, AssumeTaken: map[string]string{res.Rows[0].Takes[0]: "A1"}}))
	require.NoError(t, err)
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "bill_number", RecordID: res.Rows[0].ID,
		Ref: ref}}, later.Rows[0].Reasons)
}

// A bill without its number lands, incomplete (owner 2026-12-14: MARG bills of invoice type I have none):
// bill_number is its gap, nothing is made up, and only its source key protects it, so two of one supplier
// on one date both land. The dry run foretells the commit.
func TestImportOpeningPayables_ABillWithoutANumberLandsIncomplete(t *testing.T) {
	t.Parallel()
	r := newPayablesRig(t)
	imp := uuid.New()
	in := []command.ImportOpeningPayableRow{payable("N1", "S30", billNumber("")), payable("N2", "S30", billNumber("  ")), payable("B1", "S30")}
	dry := r.land(t, imp, true, in...)
	res := r.land(t, imp, false, in...)
	gap := completeness.GapsOf(completeness.KindOpeningPayable, []string{"bill_number"})
	for _, got := range []bulkimport.LandingResult{dry, res} {
		require.Equal(t, []bulkimport.State{"incomplete", "incomplete", "created"}, states(got), "%+v", got.Rows)
		require.Equal(t, gap, got.Rows[0].MissingFields)
		require.Equal(t, gap, got.Rows[1].MissingFields)
		require.Empty(t, got.Rows[2].MissingFields)
		require.Empty(t, got.Rows[0].Takes, "without a number only its source key protects it")
		require.Empty(t, got.Rows[0].Reasons)
	}
	require.Len(t, r.w.openings.Store, 3)
	require.Empty(t, r.stored(t, res.Rows[0].ID).Number())
	require.Empty(t, r.stored(t, res.Rows[1].ID).Number())
	require.Equal(t, int64(150000), r.stored(t, res.Rows[1].ID).OpenPaise())

	again := r.land(t, uuid.New(), false, payable("N1-v2", "S30", billNumber("")))
	require.Equal(t, []bulkimport.State{"incomplete"}, states(again), "a numberless bill never clashes")
}

// The row's Triage name is its number, else what it is (lane OA review M-3).
func TestImportOpeningPayableRow_Label(t *testing.T) {
	t.Parallel()
	require.Equal(t, "INV-1", payable("1", "S").Label())
	require.Equal(t, "opening bill", payable("1", "S", billNumber(" ")).Label())
	require.Equal(t, "opening difference", payable("1", "S", billNumber(""), entry("Opening difference")).Label())
	require.Equal(t, "on-account payment", payable("1", "S", billNumber(""), entry("On account payment")).Label())
	require.Equal(t, "PMT-1", payable("1", "S", billNumber("PMT-1"), entry("On account payment")).Label())
	require.Equal(t, "opening bill", payable("1", "S", billNumber(""), entry("Advance")).Label(), "an Entry naming no choice")
}

// The other way round: an opening bill of an invoice already billed is to fix, and its number cannot be filled in.
func TestOpeningPayable_AnInvoiceAlreadyBilledIsRefused(t *testing.T) {
	t.Parallel()
	r := newPayablesRig(t)
	r.w.billedInvoice(r.s30, "INV/B1", time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC))

	res := r.land(t, uuid.New(), false, payable("B1", "S30"), payable("B2", "S30"))
	require.Equal(t, []bulkimport.State{"to_fix", "created"}, states(res))
	require.Equal(t, bulkimport.CodeClashesWith, res.Rows[0].Reasons[0].Code)

	gap := r.w.openingBill(r.s30, "", time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC))
	err := command.NewFillOpeningPayableNumberHandler(r.w.uow, r.w.money, r.w.openings, r.w.bills, clock).Handle(t.Context(),
		command.FillOpeningPayableNumberCommand{TenantID: r.w.tenantID, OpeningPayableID: gap, Number: "inv b1"})
	require.ErrorIs(t, err, openingpayable.ErrDuplicate)
}

// A bill or a number entered while the import or the fill waits for the supplier's money lock is still seen.
func TestOpeningPayable_ABillEnteredWhileWaitingForTheSupplierLockIsRefused(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	r := newPayablesRig(t)
	lock := &racingMoneyLock{MoneyLocker: r.w.money, race: func() { r.w.billedInvoice(r.s30, "INV-B1", day) }}
	r.h = command.NewImportOpeningPayablesHandler(r.w.uow, lock, r.w.openings, r.w.bills, r.w.suppliers, r.held, r.events, clock,
		func() openingpayable.ID { return openingpayable.ID(newID()) }, uuid.New)

	res := r.land(t, uuid.New(), false, payable("B1", "S30"))
	require.Equal(t, []bulkimport.State{"to_fix"}, states(res))

	gap := r.w.openingBill(r.s30, "", day)
	lock.race = func() { r.w.billedInvoice(r.s30, "INV-B2", day) }
	err := command.NewFillOpeningPayableNumberHandler(r.w.uow, lock, r.w.openings, r.w.bills, clock).Handle(t.Context(),
		command.FillOpeningPayableNumberCommand{TenantID: r.w.tenantID, OpeningPayableID: gap, Number: "INV-B2"})
	require.ErrorIs(t, err, openingpayable.ErrDuplicate)
}
