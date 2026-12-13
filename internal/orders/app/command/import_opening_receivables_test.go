package command_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount/customeraccounttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable/openingreceivabletest"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

var (
	leadC1 = "01923400-0000-7000-8000-c1c1c1c10001"
	leadC2 = "01923400-0000-7000-8000-c2c2c2c20002"
	// companyTerms is the company's default credit terms (credit.default_terms_days).
	companyTerms = 45
)

type billsImport struct {
	h           command.ImportOpeningReceivablesHandler
	receivables *openingreceivabletest.FakeRepository
	accounts    *customeraccounttest.FakeRepository
	held        fakeHeldRows
	events      *fakeEnqueuer
	importID    uuid.UUID
}

// newBillsImport is a company whose customers C1 (an account with 30 days' terms) and C2 (an account
// leaving its terms to the company default) an earlier import landed; nothing else is known.
func newBillsImport(t *testing.T) *billsImport {
	t.Helper()
	b := &billsImport{
		receivables: openingreceivabletest.NewFakeRepository(),
		accounts:    customeraccounttest.NewFakeRepository(),
		held:        fakeHeldRows{},
		events:      &fakeEnqueuer{},
		importID:    custImport,
	}
	thirty := 30
	for _, a := range []struct {
		key, lead string
		terms     *int
	}{{"C1", leadC1, &thirty}, {"C2", leadC2, nil}} {
		origin, err := bulkimport.NewOrigin(custImport, a.key)
		require.NoError(t, err)
		acc, err := customeraccount.NewImported(custTenant, a.lead, a.terms, nil, origin, membership.ID(custActor.String()), uuid.Nil, custAt)
		require.NoError(t, err)
		require.NoError(t, b.accounts.AddMany(t.Context(), custTenant, []*customeraccount.Account{acc}))
	}
	b.h = b.handler(b.receivables, func() time.Time { return custAt }, 0)
	return b
}

// handler is the handler over receivables, now and the company's UTC offset.
func (b *billsImport) handler(receivables openingreceivable.Repository, now func() time.Time, offsetMinutes int) command.ImportOpeningReceivablesHandler {
	n := 0
	return command.NewImportOpeningReceivablesHandler(&fakeTenantUoW{}, receivables, b.accounts,
		fakeRules{rules: command.CreditRules{DefaultTermsDays: companyTerms, OffsetMinutes: offsetMinutes}}, b.held, b.events, now,
		func() string { n++; return fmt.Sprintf("01923400-0000-7000-8000-0e0e%08d", n) }, uuid.New)
}

type billOpt func(*command.ImportOpeningReceivableRow)

func billRow(key string, opts ...billOpt) command.ImportOpeningReceivableRow {
	r := command.ImportOpeningReceivableRow{Key: key}
	for _, o := range opts {
		o(&r)
	}
	return r
}

func rows(rs ...command.ImportOpeningReceivableRow) []command.ImportOpeningReceivableRow { return rs }

func customer(key string) billOpt {
	return func(r *command.ImportOpeningReceivableRow) { r.PartyKey = key }
}
func number(s string) billOpt {
	return func(r *command.ImportOpeningReceivableRow) { r.BillNumber = s }
}
func billDate(s string) billOpt {
	return func(r *command.ImportOpeningReceivableRow) { r.BillDate = s }
}
func dueDate(s string) billOpt { return func(r *command.ImportOpeningReceivableRow) { r.DueDate = s } }
func open(s string) billOpt    { return func(r *command.ImportOpeningReceivableRow) { r.OpenAmount = s } }
func entry(s string) billOpt   { return func(r *command.ImportOpeningReceivableRow) { r.Entry = s } }
func billAmount(s string) billOpt {
	return func(r *command.ImportOpeningReceivableRow) { r.BillAmount = s }
}

// aBill is a complete bill of customer C1.
func aBill(key string, opts ...billOpt) command.ImportOpeningReceivableRow {
	return billRow(key, append([]billOpt{customer("C1"), number("INV-" + key), billDate("2026-04-10"), open("100")}, opts...)...)
}

func (b *billsImport) run(t *testing.T, dry bool, rs []command.ImportOpeningReceivableRow) bulkimport.LandingResult {
	t.Helper()
	res, err := b.handle(t, dry, rs)
	require.NoError(t, err)
	return res
}

func (b *billsImport) handle(t *testing.T, dry bool, rs []command.ImportOpeningReceivableRow) (bulkimport.LandingResult, error) {
	t.Helper()
	return b.h.Handle(t.Context(), command.ImportOpeningReceivablesCommand{
		TenantID: custTenant, Actor: bulkimport.Actor{MembershipID: custActor}, CommandID: custCommand,
		Request: bulkimport.LandingRequest[command.ImportOpeningReceivableRow]{DryRun: dry, ImportID: b.importID, FileName: "open-bills.xlsx", Rows: rs},
	})
}

func commit(t *testing.T, b *billsImport, rs []command.ImportOpeningReceivableRow) bulkimport.LandingResult {
	t.Helper()
	return b.run(t, false, rs)
}

func date(s string) time.Time {
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return d
}

func (b *billsImport) receivable(t *testing.T, id string) *openingreceivable.OpeningReceivable {
	t.Helper()
	r, ok := b.receivables.Store[openingreceivable.ID(id)]
	require.True(t, ok, "no opening receivable %s", id)
	return r
}

// A bill lands as its customer's opening receivable carrying the row's own key; a customer account that
// has not landed leaves the row to fix, waiting for it (the cascade lands it on retry).
func TestImportOpeningReceivables_WaitsForItsCustomerAccount(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	res := commit(t, b, rows(
		billRow("C1|INV-88|2026-04-10", customer("C1"), number("INV-88"), billDate("2026-04-10"), open("2500")), // account terms 30
		billRow("C9|INV-1|2026-04-01", customer("C9"), number("INV-1"), billDate("2026-04-01"), open("100")),
		billRow("C1#difference", customer("C1"), entry("Opening difference"), billDate("2026-12-09"), open("-2500"))))
	require.Equal(t, []bulkimport.State{"created", "to_fix", "created"}, states(res))
	require.Equal(t, date("2026-05-10"), b.receivable(t, res.Rows[0].ID).DueOn())
	require.Equal(t, bulkimport.Reason{Code: "waiting_for", Field: "party_key", Ref: &bulkimport.Ref{Kind: "customer_accounts", SourceKey: "C9"}}, res.Rows[1].Reasons[0])

	inv := b.receivable(t, res.Rows[0].ID)
	require.Equal(t, leadC1, inv.CustomerLeadID())
	require.Equal(t, openingreceivable.KindBill, inv.Kind())
	require.Equal(t, "INV-88", inv.Number())
	require.EqualValues(t, 250000, inv.OpenPaise())
	require.Equal(t, 30, inv.TermsDays())
	require.Equal(t, custImport.String(), inv.ImportID())
	require.Equal(t, "C1|INV-88|2026-04-10", inv.Origin().SourceKey, "the record carries its own key")

	diff := b.receivable(t, res.Rows[2].ID)
	require.Equal(t, openingreceivable.KindDifference, diff.Kind())
	require.Empty(t, diff.Number())
	require.True(t, diff.IsCredit(), "a negative open amount is an advance received")
	require.Len(t, b.receivables.Registered(), 2)
}

// The sheet's party kind is not Orders' to read: a row naming one is refused by the strict decode, a
// row without is accepted.
func TestImportOpeningReceivables_RefusesPartyKind(t *testing.T) {
	t.Parallel()
	_, ok := decodeLanding[command.ImportOpeningReceivableRow](t,
		`{"dry_run":true,"file_name":"f.xlsx","rows":[{"source_key":"B1","party_kind":"Customer","party_key":"C1"}]}`)
	require.False(t, ok)
	_, ok = decodeLanding[command.ImportOpeningReceivableRow](t,
		`{"dry_run":true,"file_name":"f.xlsx","rows":[{"source_key":"B1","party_key":"C1","open_amount":"1"}]}`)
	require.True(t, ok)
}

func TestImportOpeningReceivables_ZeroOpenAmountIsToFix(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	res := commit(t, b, rows(aBill("B1", open("0")), aBill("B2", open("0.00")), aBill("B3", open("-0"))))
	for i := range res.Rows {
		require.Equal(t, bulkimport.StateToFix, res.Rows[i].State)
		require.Equal(t, []bulkimport.Reason{{Code: "invalid", Field: "open_amount"}}, res.Rows[i].Reasons)
	}
	require.Empty(t, b.receivables.Store)
}

// A rerun of the workbook is a new import: every row is already there, from the record's own key.
func TestImportOpeningReceivables_RerunPostsNothingTwice(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	rs := rows(aBill("B1"), aBill("B2"))
	first := commit(t, b, rs)
	require.Equal(t, []bulkimport.State{"created", "created"}, states(first))

	b.importID = uuid.New()
	second := commit(t, b, rs)
	require.Equal(t, []bulkimport.State{"already_there", "already_there"}, states(second))
	require.Equal(t, first.Rows[0].ID, second.Rows[0].ID)
	require.Equal(t, first.Rows[1].ID, second.Rows[1].ID)
	require.Len(t, b.receivables.Store, 2, "balances unchanged: nothing posted twice")
}

func TestImportOpeningReceivables_TheRowRules(t *testing.T) {
	t.Parallel()
	nul := "\x00"
	for name, tc := range map[string]struct {
		row  command.ImportOpeningReceivableRow
		want []bulkimport.Reason
	}{
		"no party key":                {aBill("R", customer("")), []bulkimport.Reason{{Code: "required", Field: "party_key"}}},
		"a party key no ledger holds": {aBill("R", customer("C"+nul+"1")), []bulkimport.Reason{{Code: "invalid_characters", Field: "party_key"}}},
		"a party key over 200":        {aBill("R", customer(strings.Repeat("c", 201))), []bulkimport.Reason{{Code: "too_long", Field: "party_key"}}},
		"an unknown entry":            {aBill("R", entry("Credit note")), []bulkimport.Reason{{Code: "invalid", Field: "entry"}}},
		"an entry typo, no number":    {aBill("R", entry("Opening diff"), number("")), []bulkimport.Reason{{Code: "invalid", Field: "entry"}}},
		"no number and no date":       {aBill("R", number(""), billDate("")), []bulkimport.Reason{{Code: "required", Field: "bill_date"}}},
		"a bill number over 100":      {aBill("R", number(strings.Repeat("9", 101))), []bulkimport.Reason{{Code: "too_long", Field: "bill_number"}}},
		"a bill number holding NUL":   {aBill("R", number("INV"+nul)), []bulkimport.Reason{{Code: "invalid_characters", Field: "bill_number"}}},
		"no bill date":                {aBill("R", billDate("")), []bulkimport.Reason{{Code: "required", Field: "bill_date"}}},
		"a bill date not ISO":         {aBill("R", billDate("10/04/2026")), []bulkimport.Reason{{Code: "invalid", Field: "bill_date"}}},
		"a bill date holding NUL":     {aBill("R", billDate("2026-04-1"+nul)), []bulkimport.Reason{{Code: "invalid_characters", Field: "bill_date"}}},
		"a due date not a date":       {aBill("R", dueDate("2026-02-30")), []bulkimport.Reason{{Code: "invalid", Field: "due_date"}}},
		"a due date before the bill":  {aBill("R", dueDate("2026-04-09")), []bulkimport.Reason{{Code: "invalid", Field: "due_date"}}},
		"no open amount":              {aBill("R", open("")), []bulkimport.Reason{{Code: "required", Field: "open_amount"}}},
		"an open amount not money":    {aBill("R", open("1,200")), []bulkimport.Reason{{Code: "invalid", Field: "open_amount"}}},
		"an open amount holding NUL":  {aBill("R", open("12"+nul)), []bulkimport.Reason{{Code: "invalid_characters", Field: "open_amount"}}},
		"two faults": {aBill("R", billDate(""), open("")),
			[]bulkimport.Reason{{Code: "required", Field: "bill_date"}, {Code: "required", Field: "open_amount"}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBillsImport(t)
			res := commit(t, b, rows(tc.row))
			require.Equal(t, bulkimport.StateToFix, res.Rows[0].State)
			require.Equal(t, tc.want, res.Rows[0].Reasons)
			require.Empty(t, b.receivables.Store)
			for _, n := range res.Rows[0].Notes {
				require.NotContains(t, n.Original, nul, "a note never quotes a NUL")
			}
		})
	}
}

// An opening difference has no bill number: none is required, and one given is kept.
func TestImportOpeningReceivables_ADifferenceNeedsNoNumber(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	res := commit(t, b, rows(billRow("D1", customer("C1"), entry("opening difference"), billDate("2026-12-09"), open("300"))))
	require.Equal(t, []bulkimport.State{"created"}, states(res))
	require.Equal(t, openingreceivable.KindDifference, b.receivable(t, res.Rows[0].ID).Kind())
}

func TestImportOpeningReceivables_DueDates(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	res := commit(t, b, rows(aBill("B1", dueDate("2026-04-20")), aBill("B2", customer("C2"))))
	require.Equal(t, []bulkimport.State{"created", "created"}, states(res))
	require.Equal(t, date("2026-04-20"), b.receivable(t, res.Rows[0].ID).DueOn(), "a given due date is kept")
	require.Equal(t, date("2026-05-25"), b.receivable(t, res.Rows[1].ID).DueOn(), "no account terms: the company default")
}

// The bill amount is information only: a value that is not money is dropped with a note, never a reason.
func TestImportOpeningReceivables_ABillAmountNotMoneyIsNoted(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	res := commit(t, b, rows(aBill("B1", billAmount("about 3000")), aBill("B2", billAmount("30\x0000")), aBill("B3", billAmount("3000.5"))))
	require.Equal(t, []bulkimport.State{"created", "created", "created"}, states(res))
	require.Equal(t, []completeness.Note{{Field: "bill_amount", Code: "invalid", Original: "about 3000"}}, res.Rows[0].Notes)
	require.Equal(t, []completeness.Note{{Field: "bill_amount", Code: "invalid_characters"}}, res.Rows[1].Notes)
	require.Nil(t, b.receivable(t, res.Rows[0].ID).BillAmountPaise())
	require.EqualValues(t, 300050, *b.receivable(t, res.Rows[2].ID).BillAmountPaise())
}

func TestImportOpeningReceivables_ADryRunWritesNothing(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	res, err := b.h.Handle(t.Context(), command.ImportOpeningReceivablesCommand{
		TenantID: custTenant, Actor: bulkimport.Actor{MembershipID: custActor},
		Request: bulkimport.LandingRequest[command.ImportOpeningReceivableRow]{DryRun: true, ImportID: custImport, Rows: rows(
			aBill("B1"), aBill("B2", customer("C7")), aBill("B3", customer("C8")), aBill("B4", open("x"))),
			AssumeKeys: map[bulkimport.Kind][]string{bulkimport.KindCustomerAccounts: {"C7"}}},
	})
	require.NoError(t, err)
	require.Equal(t, []bulkimport.State{"created", "created", "to_fix", "to_fix"}, states(res))
	for _, r := range res.Rows {
		require.Empty(t, r.ID)
	}
	require.Empty(t, b.receivables.Store)
	require.Empty(t, b.events.events)
}

// A commit puts its facts on the one event the import log and the inbox read: the claims, the held
// rows (each to-fix row once, a wait naming its parent) and the receivables posted.
func TestImportOpeningReceivables_ACommitHoldsToFixRowsAndEmitsOneEvent(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	res := commit(t, b, rows(
		aBill("B1"),
		aBill("B2", customer("C9")),
		aBill("B3", open("0"), billAmount("1\x00")),
		aBill("B1")))
	require.Equal(t, []bulkimport.State{"created", "to_fix", "to_fix", "to_fix"}, states(res))
	require.Contains(t, res.Rows[2].Notes, completeness.Note{Field: "bill_amount", Code: "invalid_characters"},
		"the held copy loses the NUL: the row says so once")
	require.Len(t, res.Rows[2].Notes, 1)

	require.Len(t, b.events.events, 1)
	evt, ok := chunkEvent[integrationevents.OpeningReceivablesImportedV1](b.events.events)
	require.True(t, ok)
	require.Equal(t, integrationevents.TopicOpeningReceivablesImportedV1, evt.Topic())
	require.Equal(t, bulkimport.KindOpeningReceivables, evt.Kind)
	require.Equal(t, custTenant.String(), evt.TenantID().String())
	require.Equal(t, 1, evt.Created)
	require.Equal(t, 3, evt.Failed)
	require.Equal(t, []bulkimport.Claim{{SourceKey: "B1", RecordID: res.Rows[0].ID}}, evt.Claims)
	require.Equal(t, []string{"B2", "B3", "B1"}, heldSourceKeys(evt.Holds))
	require.Equal(t, &bulkimport.Ref{Kind: bulkimport.KindCustomerAccounts, SourceKey: "C9"}, evt.Holds[0].WaitingFor)
	require.Nil(t, evt.Holds[1].WaitingFor)
	require.Equal(t, []uuid.UUID{uuid.MustParse(res.Rows[0].ID)}, evt.ReceivableIDs)
	require.Equal(t, custActor, evt.ActorMembershipID)
	require.False(t, evt.Retry)
}

func heldSourceKeys(holds []bulkimport.Held) []string {
	out := []string{}
	for _, h := range holds {
		out = append(out, h.SourceKey)
	}
	return out
}

func TestImportOpeningReceivables_ACommitWithoutACommandIDIsRefused(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	_, err := b.h.Handle(t.Context(), command.ImportOpeningReceivablesCommand{TenantID: custTenant, Actor: bulkimport.Actor{MembershipID: custActor},
		Request: bulkimport.LandingRequest[command.ImportOpeningReceivableRow]{ImportID: custImport, Rows: rows(aBill("B1"))}})
	require.ErrorIs(t, err, bulkimport.ErrCommandIDRequired)
	require.Empty(t, b.receivables.Store)
}

func TestImportOpeningReceivableRow_Label(t *testing.T) {
	t.Parallel()
	require.Equal(t, "INV-1", billRow("B", number(" INV-1 ")).Label())
	// never empty: Bill number is required only on a bill, which normaliseBill judges with the row's other faults
	require.Equal(t, "opening bill", billRow("B").Label())
	require.Equal(t, "opening difference", billRow("B", entry("Opening difference")).Label())
	// an on-account receipt without a number is named as what it is (lane OA review M-3)
	require.Equal(t, "on-account receipt", billRow("B", entry("On account receipt")).Label())
	require.Equal(t, "RCT-1", billRow("B", entry("On account receipt"), number("RCT-1")).Label())
	require.Equal(t, "opening bill", billRow("B", entry("Opening diff")).Label(), "an Entry naming no choice")
}

// clashOf is the clashes_with reason naming field and the record.
func clashOf(field, recordID string) bulkimport.Reason {
	return bulkimport.Reason{Code: bulkimport.CodeClashesWith, Field: field, RecordID: recordID}
}

// One bill under two source keys posts once (final review I1): the MARG builder's `#2` suffix on a
// repeated key, in one chunk, is to fix and clashes with the earlier row's record; so is a second
// opening difference of one customer.
func TestImportOpeningReceivables_NaturalKeyClashIsToFix(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	difference := func(key string) command.ImportOpeningReceivableRow {
		return billRow(key, customer("C1"), entry("Opening difference"), billDate("2026-12-09"), open("-250"))
	}
	res := commit(t, b, rows(aBill("B1"), aBill("B1#2", number("INV-B1")), difference("D1"), difference("D1#2"),
		aBill("B1-next-year", number("INV-B1"), billDate("2027-04-10"))))
	require.Equal(t, []bulkimport.State{"created", "to_fix", "created", "to_fix", "to_fix"}, states(res))
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "bill_number", RecordID: res.Rows[0].ID,
		Ref: &bulkimport.Ref{Kind: bulkimport.KindOpeningReceivables, SourceKey: "B1"}}}, res.Rows[1].Reasons)
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "entry", RecordID: res.Rows[2].ID,
		Ref: &bulkimport.Ref{Kind: bulkimport.KindOpeningReceivables, SourceKey: "D1"}}}, res.Rows[3].Reasons)
	require.Equal(t, []bulkimport.Reason{{Code: "invalid", Field: "bill_date"}}, res.Rows[4].Reasons,
		"a bill dated after the company's business day is not from the old books (M10)")
	require.Len(t, b.receivables.Store, 2, "the bill and the difference post once")
	evt, _ := chunkEvent[integrationevents.OpeningReceivablesImportedV1](b.events.events)
	require.Equal(t, []string{"B1#2", "D1#2", "B1-next-year"}, heldSourceKeys(evt.Holds))
	require.Equal(t, res.Rows[0].ID, evt.Holds[0].Reasons[0].RecordID, "the inbox holds the clash with its record")
}

// A re-export whose key for a bill changed (the source key drifted) lands nothing twice: each row is to
// fix and clashes with the record already posted, on a dry run too.
func TestImportOpeningReceivables_ADriftedSourceKeyClashesWithThePostedRecord(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	first := commit(t, b, rows(aBill("B1"),
		billRow("D1", customer("C1"), entry("Opening difference"), billDate("2026-12-09"), open("-250"))))
	require.Equal(t, []bulkimport.State{"created", "created"}, states(first))

	drifted := rows(aBill("B1-v2", number("INV-B1"), open("90")),
		billRow("D1-v2", customer("C1"), entry("Opening difference"), billDate("2026-12-10"), open("-300")),
		aBill("B2", number("INV-B1"), billDate("2026-04-11")))
	want := [][]bulkimport.Reason{{clashOf("bill_number", first.Rows[0].ID)}, {clashOf("entry", first.Rows[1].ID)}, nil}
	b.importID = uuid.New()
	dry := b.run(t, true, drifted)
	require.Equal(t, []bulkimport.State{"to_fix", "to_fix", "created"}, states(dry))
	for i, w := range want {
		require.Equal(t, w, dry.Rows[i].Reasons, "dry run row %d", i)
	}

	again := commit(t, b, drifted)
	require.Equal(t, []bulkimport.State{"to_fix", "to_fix", "created"}, states(again), "another date is another bill")
	for i, w := range want {
		require.Equal(t, w, again.Rows[i].Reasons, "row %d", i)
	}
	require.Len(t, b.receivables.Store, 3, "nothing posted twice: B1, D1 and the new B2")
}

// racedReceivables reads no opening (the commit judged its rows before another commit posted them) and
// then meets the unique index on the write.
type racedReceivables struct {
	*openingreceivabletest.FakeRepository
}

func (racedReceivables) AddMany(context.Context, tenant.ID, []*openingreceivable.OpeningReceivable) error {
	return openingreceivable.ErrDuplicate
}

func (racedReceivables) ListIDsByKey(context.Context, tenant.ID, []openingreceivable.Key) (map[openingreceivable.Key]openingreceivable.ID, error) {
	return map[openingreceivable.Key]openingreceivable.ID{}, nil
}

// A natural key another commit posted after the chunk was judged (the unique index's 23505, the
// repository's ErrDuplicate) is the import's 409: the chunk rolls back whole.
func TestImportOpeningReceivables_ANaturalKeyTakenMeanwhileIsAConflict(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	commit(t, b, rows(aBill("B1")))
	h := b.handler(racedReceivables{b.receivables}, func() time.Time { return custAt }, 0)
	_, err := h.Handle(t.Context(), command.ImportOpeningReceivablesCommand{TenantID: custTenant, Actor: bulkimport.Actor{MembershipID: custActor},
		CommandID: custCommand, Request: bulkimport.LandingRequest[command.ImportOpeningReceivableRow]{ImportID: uuid.New(), Rows: rows(aBill("B1-v2", number("INV-B1")))}})
	require.ErrorIs(t, err, bulkimport.ErrConflict)
	require.ErrorIs(t, err, openingreceivable.ErrDuplicate)
	require.Len(t, b.receivables.Store, 1)
}

// A bill is from the old books: one dated after the company's business day is invalid (M10). The
// business day is the company's, at its UTC offset.
func TestImportOpeningReceivables_ABillDateAfterTheBusinessDayIsInvalid(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		offset int
		date   string
		want   bulkimport.State
	}{
		"the business day itself":          {0, "2026-12-10", bulkimport.StateCreated},
		"the day after":                    {0, "2026-12-11", bulkimport.StateToFix},
		"year 9999":                        {0, "9999-12-31", bulkimport.StateToFix},
		"already tomorrow at +14:00 hours": {14 * 60, "2026-12-11", bulkimport.StateCreated},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBillsImport(t)
			b.h = b.handler(b.receivables, func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) }, tc.offset)
			res := commit(t, b, rows(aBill("B1", billDate(tc.date))))
			require.Equal(t, tc.want, res.Rows[0].State)
			if tc.want == bulkimport.StateToFix {
				require.Equal(t, []bulkimport.Reason{{Code: "invalid", Field: "bill_date"}}, res.Rows[0].Reasons)
			}
		})
	}
}

// A retry lands the held row under the import that held it; a bill still waiting for its account stays
// to fix and says so.
func TestImportOpeningReceivables_RetryLandsUnderTheHeldImport(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	heldImport := uuid.New()
	ready := held(t, bulkimport.KindOpeningReceivables, heldImport, "B1", 2, aBill("B1"))
	waiting := held(t, bulkimport.KindOpeningReceivables, heldImport, "B2", 1, aBill("B2", customer("C9")))
	b.held[ready.RowID], b.held[waiting.RowID] = ready, waiting

	res, err := b.h.Handle(t.Context(), command.ImportOpeningReceivablesCommand{TenantID: custTenant, Actor: bulkimport.Actor{MembershipID: custActor},
		Retry: &bulkimport.RetryOf{Rows: []bulkimport.RowRef{{RowID: ready.RowID, Version: 2}, {RowID: waiting.RowID, Version: 1}}}})
	require.NoError(t, err)
	require.Equal(t, heldImport, res.ImportID)
	require.Equal(t, []bulkimport.State{"created", "to_fix"}, states(res))
	require.Equal(t, heldImport.String(), b.receivable(t, res.Rows[0].ID).ImportID())

	evt, _ := chunkEvent[integrationevents.OpeningReceivablesImportedV1](b.events.events)
	require.True(t, evt.Retry)
	require.Empty(t, evt.Holds, "a retried row is in the inbox already")
	require.Len(t, evt.Retried, 2)
	require.Equal(t, bulkimport.RetriedRow{RowID: ready.RowID, Version: 2, State: bulkimport.StateCreated}, evt.Retried[0])
	require.Equal(t, bulkimport.StateToFix, evt.Retried[1].State)
	require.Equal(t, &bulkimport.Ref{Kind: bulkimport.KindCustomerAccounts, SourceKey: "C9"}, evt.Retried[1].WaitingFor)

	_, err = b.h.Handle(t.Context(), command.ImportOpeningReceivablesCommand{TenantID: custTenant, Actor: bulkimport.Actor{MembershipID: custActor},
		Retry: &bulkimport.RetryOf{Rows: []bulkimport.RowRef{{RowID: ready.RowID, Version: 1}}}})
	require.ErrorIs(t, err, bulkimport.ErrHeldRowMoved)
}

// anOnAccount is an on-account receipt of customer C1: money it paid that the old books never set against a
// bill (MARG's `*` bill, invoice type O; owner 2026-12-14).
func anOnAccount(key string, opts ...billOpt) command.ImportOpeningReceivableRow {
	return billRow(key, append([]billOpt{customer("C1"), entry("On-account receipt"), number("RCPT-" + key), billDate("2026-04-10"),
		open("-100")}, opts...)...)
}

// An on-account receipt lands as a credit on the customer's account, never a bill: due on its own date,
// no terms. Its voucher number is optional; one without takes no unique value.
func TestImportOpeningReceivables_AnOnAccountReceiptLandsAsACredit(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	res := commit(t, b, rows(anOnAccount("A1"), anOnAccount("A2", number("")), anOnAccount("A3", number(""), entry("on account receipt"))))
	require.Equal(t, []bulkimport.State{"created", "created", "created"}, states(res), "%+v", res.Rows)
	r := b.receivable(t, res.Rows[0].ID)
	require.Equal(t, openingreceivable.KindOnAccount, r.Kind())
	require.Equal(t, "RCPT-A1", r.Number())
	require.Equal(t, int64(-10000), r.OpenPaise())
	require.Equal(t, date("2026-04-10"), r.DueOn())
	require.Zero(t, r.TermsDays())
	require.Len(t, res.Rows[0].Takes, 1)
	require.Empty(t, res.Rows[1].Takes, "without a number only its source key protects it")
	require.Empty(t, b.receivable(t, res.Rows[2].ID).Number())
}

func TestImportOpeningReceivables_OnAccountRowRules(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		row  command.ImportOpeningReceivableRow
		want []bulkimport.Reason
	}{
		"a supplier's entry on a customer's row": {anOnAccount("R", entry("On-account payment")), []bulkimport.Reason{{Code: "invalid", Field: "entry"}}},
		"a zero amount":                          {anOnAccount("R", open("0")), []bulkimport.Reason{{Code: "invalid", Field: "open_amount"}}},
		"a positive amount":                      {anOnAccount("R", open("100")), []bulkimport.Reason{{Code: "invalid", Field: "open_amount"}}},
		"no amount":                              {anOnAccount("R", open("")), []bulkimport.Reason{{Code: "required", Field: "open_amount"}}},
		"no date":                                {anOnAccount("R", billDate("")), []bulkimport.Reason{{Code: "required", Field: "bill_date"}}},
		"a date after the business day":          {anOnAccount("R", billDate("2026-12-11")), []bulkimport.Reason{{Code: "invalid", Field: "bill_date"}}},
		"a number over 100":                      {anOnAccount("R", number(strings.Repeat("9", 101))), []bulkimport.Reason{{Code: "too_long", Field: "bill_number"}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBillsImport(t)
			res := commit(t, b, rows(tc.row))
			require.Equal(t, bulkimport.StateToFix, res.Rows[0].State)
			require.Equal(t, tc.want, res.Rows[0].Reasons)
			require.Empty(t, b.receivables.Store)
		})
	}
}

// An on-account receipt has no due date and no bill amount: a value given is dropped with a note, and the
// row still lands.
func TestImportOpeningReceivables_AnOnAccountReceiptDropsItsDueDateAndBillAmount(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	res := commit(t, b, rows(anOnAccount("A1", dueDate("2026-05-01"), billAmount("500")), anOnAccount("A2", dueDate("soon"), billAmount("lots"))))
	require.Equal(t, []bulkimport.State{"created", "created"}, states(res), "%+v", res.Rows)
	require.Equal(t, []completeness.Note{{Field: "due_date", Code: "not_applicable", Original: "2026-05-01"},
		{Field: "bill_amount", Code: "not_applicable", Original: "500"}}, res.Rows[0].Notes)
	require.Equal(t, []completeness.Note{{Field: "due_date", Code: "not_applicable", Original: "soon"},
		{Field: "bill_amount", Code: "not_applicable", Original: "lots"}}, res.Rows[1].Notes)
	r := b.receivable(t, res.Rows[0].ID)
	require.Equal(t, date("2026-04-10"), r.DueOn())
	require.Nil(t, r.BillAmountPaise())
}

// An on-account receipt with a number is posted once per (customer, number, date), as a bill is: a repeat
// in the chunk, or of one already posted, clashes; one without a number never does, and a bill of the same
// number and date is another entry.
func TestImportOpeningReceivables_AnOnAccountReceiptIsPostedOnce(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	res := commit(t, b, rows(anOnAccount("A1"), anOnAccount("A1#2", number("RCPT-A1")), anOnAccount("N1", number("")),
		anOnAccount("N2", number("")), aBill("B1", number("RCPT-A1"))))
	require.Equal(t, []bulkimport.State{"created", "to_fix", "created", "created", "created"}, states(res), "%+v", res.Rows)
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "bill_number", RecordID: res.Rows[0].ID,
		Ref: &bulkimport.Ref{Kind: bulkimport.KindOpeningReceivables, SourceKey: "A1"}}}, res.Rows[1].Reasons)

	b.importID = uuid.New()
	again := commit(t, b, rows(anOnAccount("A1-v2", number("RCPT-A1")), anOnAccount("N3", number(""))))
	require.Equal(t, []bulkimport.State{"to_fix", "created"}, states(again))
	require.Equal(t, []bulkimport.Reason{clashOf("bill_number", res.Rows[0].ID)}, again.Rows[0].Reasons)
	require.Len(t, b.receivables.Store, 5)
}

// A repeat across chunks: the dry run of the later chunk names the earlier chunk's row through assume_taken,
// as it does for a bill; a commit names the record this import posted, and the row.
func TestImportOpeningReceivables_AnOnAccountRepeatAcrossChunks(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	first := b.run(t, true, rows(anOnAccount("A1")))
	require.Len(t, first.Rows[0].Takes, 1)
	taken := map[string]string{first.Rows[0].Takes[0]: "A1"}
	ref := &bulkimport.Ref{Kind: bulkimport.KindOpeningReceivables, SourceKey: "A1"}
	later := func(dry bool) bulkimport.LandingResult {
		res, err := b.h.Handle(t.Context(), command.ImportOpeningReceivablesCommand{
			TenantID: custTenant, Actor: bulkimport.Actor{MembershipID: custActor}, CommandID: custCommand,
			Request: bulkimport.LandingRequest[command.ImportOpeningReceivableRow]{DryRun: dry, ImportID: b.importID,
				Rows: rows(anOnAccount("A1#2", number("RCPT-A1"))), AssumeTaken: taken},
		})
		require.NoError(t, err)
		return res
	}
	dry := later(true)
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "bill_number", Ref: ref}}, dry.Rows[0].Reasons)

	posted := commit(t, b, rows(anOnAccount("A1")))
	got := later(false)
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "bill_number", RecordID: posted.Rows[0].ID, Ref: ref}},
		got.Rows[0].Reasons)
}

// A bill without its number lands, incomplete (owner 2026-12-14: MARG bills of invoice type I have none):
// bill_number is its gap, nothing is made up, and only its source key protects it, so two of one customer
// on one date both land. The dry run foretells the commit.
func TestImportOpeningReceivables_ABillWithoutANumberLandsIncomplete(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	in := rows(aBill("N1", number("")), aBill("N2", number("  ")), aBill("B1"))
	dry := b.run(t, true, in)
	res := commit(t, b, in)
	gap := completeness.GapsOf(completeness.KindOpeningReceivable, []string{"bill_number"})
	for _, got := range []bulkimport.LandingResult{dry, res} {
		require.Equal(t, []bulkimport.State{"incomplete", "incomplete", "created"}, states(got), "%+v", got.Rows)
		require.Equal(t, gap, got.Rows[0].MissingFields)
		require.Equal(t, gap, got.Rows[1].MissingFields)
		require.Empty(t, got.Rows[2].MissingFields)
		require.Empty(t, got.Rows[0].Takes, "without a number only its source key protects it")
		require.Empty(t, got.Rows[0].Reasons)
	}
	require.Len(t, b.receivables.Store, 3)
	require.Empty(t, b.receivable(t, res.Rows[0].ID).Number())
	require.Empty(t, b.receivable(t, res.Rows[1].ID).Number())
	require.Equal(t, int64(10000), b.receivable(t, res.Rows[1].ID).OpenPaise())

	b.importID = uuid.New()
	again := commit(t, b, rows(aBill("N1-v2", number(""))))
	require.Equal(t, []bulkimport.State{"incomplete"}, states(again), "a numberless bill never clashes")
}
