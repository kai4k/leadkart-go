package command_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount/customeraccounttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable/openingreceivabletest"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

var (
	leadC1     = "01923400-0000-7000-8000-c1c1c1c10001"
	supplierS1 = "01923400-0000-7000-8000-515151510001"
	// companyTerms is the company's default credit terms (credit.default_terms_days).
	companyTerms = 45
	// s1Terms is supplier S1's payment terms, as Purchase answers them.
	s1Terms = 15
)

// fakeOpeningPayables is Purchase's opening payables as the import sees them: the supplier terms it
// answers and the bills it landed (ids minted in order). failWith makes Land fail (Purchase refusing
// the chunk's bills: the chunk must roll back whole).
type fakeOpeningPayables struct {
	terms    map[string]int
	landed   []command.SupplierBill
	ids      []string
	failWith error
	n        int
}

func (f *fakeOpeningPayables) Land(ctx context.Context, _ tenant.ID, actor bulkimport.Actor, importID string, bills []command.SupplierBill) ([]string, error) {
	if f.failWith != nil {
		return nil, f.failWith
	}
	if actor.MembershipID == uuid.Nil && actor.OperatorPersonID == uuid.Nil {
		return nil, errors.New("fake payables: no author")
	}
	if _, err := uuid.Parse(importID); err != nil {
		return nil, fmt.Errorf("fake payables: import id: %w", err)
	}
	held, err := f.IDsByKey(ctx, "", supplierKeys(bills))
	if err != nil || len(held) > 0 {
		return nil, fmt.Errorf("%w: fake payables: a natural key is posted already", bulkimport.ErrConflict)
	}
	ids := make([]string, len(bills))
	for i := range bills {
		f.n++
		ids[i] = fmt.Sprintf("01923400-0000-7000-8000-5a5a%08d", f.n)
	}
	f.landed = append(f.landed, bills...)
	f.ids = append(f.ids, ids...)
	return ids, nil
}

// IDsByKey answers the landed bills holding one of keys, as Purchase's unique indexes key them.
func (f *fakeOpeningPayables) IDsByKey(_ context.Context, _ tenant.ID, keys []command.SupplierBillKey) (map[command.SupplierBillKey]string, error) {
	asked := map[command.SupplierBillKey]bool{}
	for _, k := range keys {
		asked[k] = true
	}
	out := map[command.SupplierBillKey]string{}
	for i, b := range f.landed {
		k := command.SupplierBillKey{SupplierID: b.SupplierID, Kind: b.Kind}
		if b.Kind == "bill" {
			k.Number, k.BillDate = b.Number, b.BillDate
		}
		if asked[k] {
			out[k] = f.ids[i]
		}
	}
	return out, nil
}

func (f *fakeOpeningPayables) SupplierTerms(_ context.Context, _ tenant.ID, ids []string) (map[string]int, error) {
	out := map[string]int{}
	for _, id := range ids {
		if d, ok := f.terms[id]; ok {
			out[id] = d
		}
	}
	return out, nil
}

type billsImport struct {
	h           command.ImportOpeningBillsHandler
	ledger      *fakeImportLedger
	receivables *openingreceivabletest.FakeRepository
	accounts    *customeraccounttest.FakeRepository
	payables    *fakeOpeningPayables
	events      *fakeEnqueuer
	importID    uuid.UUID
}

// newBillsImport is a company whose customer C1 (an account with 30 days' terms) and supplier S1
// (15 days) an earlier import landed; nothing else is known.
func newBillsImport(t *testing.T) *billsImport {
	t.Helper()
	b := &billsImport{
		ledger:      newFakeImportLedger(),
		receivables: openingreceivabletest.NewFakeRepository(),
		accounts:    customeraccounttest.NewFakeRepository(),
		payables:    &fakeOpeningPayables{terms: map[string]int{supplierS1: s1Terms}},
		events:      &fakeEnqueuer{},
		importID:    custImport,
	}
	b.ledger.claim(bulkimport.KindCustomerAccounts, "C1", leadC1)
	b.ledger.claim(bulkimport.KindSuppliers, "S1", supplierS1)
	thirty := 30
	acc, err := customeraccount.NewImported(custTenant, leadC1, &thirty, nil, "", custActor, custAt)
	require.NoError(t, err)
	require.NoError(t, b.accounts.AddMany(t.Context(), custTenant, []*customeraccount.Account{acc}))
	n := 0
	b.h = command.NewImportOpeningBillsHandler(&fakeTenantUoW{}, b.receivables, b.accounts,
		fakeRules{rules: command.CreditRules{DefaultTermsDays: companyTerms}}, b.payables, b.ledger, b.events, allowAll{},
		func() time.Time { return custAt },
		func() string { n++; return fmt.Sprintf("01923400-0000-7000-8000-0e0e%08d", n) },
		uuid.New)
	return b
}

type billOpt func(*command.ImportOpeningBillRow)

func billRow(key string, opts ...billOpt) command.ImportOpeningBillRow {
	r := command.ImportOpeningBillRow{Key: key}
	for _, o := range opts {
		o(&r)
	}
	return r
}

func rows(rs ...command.ImportOpeningBillRow) []command.ImportOpeningBillRow { return rs }

func customer(key string) billOpt {
	return func(r *command.ImportOpeningBillRow) { r.PartyKind, r.PartyKey = "Customer", key }
}

func supplier(key string) billOpt {
	return func(r *command.ImportOpeningBillRow) { r.PartyKind, r.PartyKey = "Supplier", key }
}
func number(s string) billOpt   { return func(r *command.ImportOpeningBillRow) { r.BillNumber = s } }
func billDate(s string) billOpt { return func(r *command.ImportOpeningBillRow) { r.BillDate = s } }
func dueDate(s string) billOpt  { return func(r *command.ImportOpeningBillRow) { r.DueDate = s } }
func open(s string) billOpt     { return func(r *command.ImportOpeningBillRow) { r.OpenAmount = s } }
func entry(s string) billOpt    { return func(r *command.ImportOpeningBillRow) { r.Entry = s } }
func billAmount(s string) billOpt {
	return func(r *command.ImportOpeningBillRow) { r.BillAmount = s }
}

// aBill is a complete bill of customer C1.
func aBill(key string, opts ...billOpt) command.ImportOpeningBillRow {
	return billRow(key, append([]billOpt{customer("C1"), number("INV-" + key), billDate("2026-04-10"), open("100")}, opts...)...)
}

func (b *billsImport) run(t *testing.T, dry bool, rs []command.ImportOpeningBillRow) bulkimport.LandingResult {
	t.Helper()
	res, err := b.handle(t, dry, rs)
	require.NoError(t, err)
	return res
}

func (b *billsImport) handle(t *testing.T, dry bool, rs []command.ImportOpeningBillRow) (bulkimport.LandingResult, error) {
	t.Helper()
	return b.h.Handle(t.Context(), command.ImportOpeningBillsCommand{
		TenantID: custTenant, Actor: bulkimport.Actor{MembershipID: custActor}, CommandID: custCommand,
		Request: bulkimport.LandingRequest[command.ImportOpeningBillRow]{DryRun: dry, ImportID: b.importID, FileName: "open-bills.xlsx", Rows: rs},
	})
}

func commit(t *testing.T, b *billsImport, rs []command.ImportOpeningBillRow) bulkimport.LandingResult {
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

func TestImportOpeningBills_RowsLandInTheirStates(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	res := commit(t, b, rows(
		billRow("C1|INV-88|2026-04-10", customer("C1"), number("INV-88"), billDate("2026-04-10"), open("2500")), // account terms 30
		billRow("S1|PB-7|2026-03-01", supplier("S1"), number("PB-7"), billDate("2026-03-01"), open("1200")),
		billRow("C9|INV-1|2026-04-01", customer("C9"), number("INV-1"), billDate("2026-04-01"), open("100")),
		billRow("C1#difference", customer("C1"), entry("Opening difference"), billDate("2026-12-09"), open("-2500"))))
	require.Equal(t, []bulkimport.State{"created", "created", "to_fix", "created"}, states(res))
	require.Equal(t, date("2026-05-10"), b.receivable(t, res.Rows[0].ID).DueOn())
	require.Equal(t, bulkimport.Reason{Code: "waiting_for", Field: "party_key", Ref: &bulkimport.Ref{Kind: "customer_accounts", SourceKey: "C9"}}, res.Rows[2].Reasons[0])

	inv := b.receivable(t, res.Rows[0].ID)
	require.Equal(t, leadC1, inv.CustomerLeadID())
	require.Equal(t, openingreceivable.KindBill, inv.Kind())
	require.Equal(t, "INV-88", inv.Number())
	require.EqualValues(t, 250000, inv.OpenPaise())
	require.Equal(t, 30, inv.TermsDays())
	require.Equal(t, custImport.String(), inv.ImportID())

	diff := b.receivable(t, res.Rows[3].ID)
	require.Equal(t, openingreceivable.KindDifference, diff.Kind())
	require.Empty(t, diff.Number())
	require.True(t, diff.IsCredit(), "a negative open amount is an advance received")

	require.Len(t, b.payables.landed, 1)
	require.Equal(t, command.SupplierBill{SupplierID: supplierS1, Kind: "bill", Number: "PB-7", BillDate: date("2026-03-01"),
		TermsDays: s1Terms, OpenPaise: 120000}, b.payables.landed[0], "a supplier bill without a due date is due after the supplier's terms")
	require.NotEmpty(t, res.Rows[1].ID)
	require.Len(t, b.receivables.Store, 2, "the supplier's bill is not a receivable")
}

func TestImportOpeningBills_ZeroOpenAmountIsToFix(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	res := commit(t, b, rows(aBill("B1", open("0")), aBill("B2", open("0.00")), aBill("B3", open("-0"))))
	for i := range res.Rows {
		require.Equal(t, bulkimport.StateToFix, res.Rows[i].State)
		require.Equal(t, []bulkimport.Reason{{Code: "invalid", Field: "open_amount"}}, res.Rows[i].Reasons)
	}
	require.Empty(t, b.receivables.Store)
}

func TestImportOpeningBills_RerunPostsNothingTwice(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	rs := rows(aBill("B1"), billRow("P1", supplier("S1"), number("PB-1"), billDate("2026-03-01"), open("500")))
	first := commit(t, b, rs)
	require.Equal(t, []bulkimport.State{"created", "created"}, states(first))

	b.importID = uuid.New() // a rerun of the workbook is a new import
	second := commit(t, b, rs)
	require.Equal(t, []bulkimport.State{"already_there", "already_there"}, states(second))
	require.Equal(t, first.Rows[0].ID, second.Rows[0].ID)
	require.Equal(t, first.Rows[1].ID, second.Rows[1].ID)
	require.Len(t, b.receivables.Store, 1, "balances unchanged: nothing posted twice")
	require.Len(t, b.payables.landed, 1)
}

func TestImportOpeningBills_TheRowRules(t *testing.T) {
	t.Parallel()
	nul := "\x00"
	for name, tc := range map[string]struct {
		row  command.ImportOpeningBillRow
		want []bulkimport.Reason
	}{
		"an unknown party kind":       {aBill("R", func(r *command.ImportOpeningBillRow) { r.PartyKind = "Agent" }), []bulkimport.Reason{{Code: "invalid", Field: "party_kind"}}},
		"no party kind":               {aBill("R", func(r *command.ImportOpeningBillRow) { r.PartyKind = " " }), []bulkimport.Reason{{Code: "required", Field: "party_kind"}}},
		"a party kind holding NUL":    {aBill("R", func(r *command.ImportOpeningBillRow) { r.PartyKind = "Cust" + nul }), []bulkimport.Reason{{Code: "invalid_characters", Field: "party_kind"}}},
		"no party key":                {aBill("R", customer("")), []bulkimport.Reason{{Code: "required", Field: "party_key"}}},
		"a party key no ledger holds": {aBill("R", customer("C"+nul+"1")), []bulkimport.Reason{{Code: "invalid_characters", Field: "party_key"}}},
		"a party key over 200":        {aBill("R", customer(strings.Repeat("c", 201))), []bulkimport.Reason{{Code: "too_long", Field: "party_key"}}},
		"a supplier not yet landed":   {aBill("R", supplier("S9")), []bulkimport.Reason{{Code: "waiting_for", Field: "party_key", Ref: &bulkimport.Ref{Kind: "suppliers", SourceKey: "S9"}}}},
		"an unknown entry":            {aBill("R", entry("Credit note")), []bulkimport.Reason{{Code: "invalid", Field: "entry"}}},
		"an entry typo, no number":    {aBill("R", entry("Opening diff"), number("")), []bulkimport.Reason{{Code: "invalid", Field: "entry"}}},
		"no number and no date":       {aBill("R", number(""), billDate("")), []bulkimport.Reason{{Code: "required", Field: "bill_number"}, {Code: "required", Field: "bill_date"}}},
		"a bill without its number":   {aBill("R", number("")), []bulkimport.Reason{{Code: "required", Field: "bill_number"}}},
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
func TestImportOpeningBills_ADifferenceNeedsNoNumber(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	res := commit(t, b, rows(
		billRow("D1", customer("C1"), entry("opening difference"), billDate("2026-12-09"), open("300")),
		billRow("D2", supplier("S1"), entry("Opening Difference"), number("OB/26"), billDate("2026-12-09"), open("-75.5"))))
	require.Equal(t, []bulkimport.State{"created", "created"}, states(res))
	require.Equal(t, openingreceivable.KindDifference, b.receivable(t, res.Rows[0].ID).Kind())
	require.Equal(t, command.SupplierBill{SupplierID: supplierS1, Kind: "difference", Number: "OB/26", BillDate: date("2026-12-09"),
		TermsDays: s1Terms, OpenPaise: -7550}, b.payables.landed[0])
}

func TestImportOpeningBills_DueDates(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	b.ledger.claim(bulkimport.KindCustomerAccounts, "C2", "01923400-0000-7000-8000-c2c2c2c20002") // no account
	res := commit(t, b, rows(
		aBill("B1", dueDate("2026-04-20")),
		aBill("B2", customer("C2")),
		billRow("P1", supplier("S1"), number("PB-1"), billDate("2026-03-01"), dueDate("2026-03-31"), open("10"))))
	require.Equal(t, []bulkimport.State{"created", "created", "created"}, states(res))
	require.Equal(t, date("2026-04-20"), b.receivable(t, res.Rows[0].ID).DueOn(), "a given due date is kept")
	require.Equal(t, date("2026-05-25"), b.receivable(t, res.Rows[1].ID).DueOn(), "no account terms: the company default")
	require.Equal(t, date("2026-03-31"), b.payables.landed[0].DueOn)
}

// The bill amount is information only: a value that is not money is dropped with a note, never a reason.
func TestImportOpeningBills_ABillAmountNotMoneyIsNoted(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	res := commit(t, b, rows(aBill("B1", billAmount("about 3000")), aBill("B2", billAmount("30\x0000")), aBill("B3", billAmount("3000.5"))))
	require.Equal(t, []bulkimport.State{"created", "created", "created"}, states(res))
	require.Equal(t, []completeness.Note{{Field: "bill_amount", Code: "invalid", Original: "about 3000"}}, res.Rows[0].Notes)
	require.Equal(t, []completeness.Note{{Field: "bill_amount", Code: "invalid_characters"}}, res.Rows[1].Notes)
	require.Nil(t, b.receivable(t, res.Rows[0].ID).BillAmountPaise())
	require.EqualValues(t, 300050, *b.receivable(t, res.Rows[2].ID).BillAmountPaise())
}

func TestImportOpeningBills_ADryRunWritesNothing(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	res, err := b.h.Handle(t.Context(), command.ImportOpeningBillsCommand{
		TenantID: custTenant, Actor: bulkimport.Actor{MembershipID: custActor},
		Request: bulkimport.LandingRequest[command.ImportOpeningBillRow]{DryRun: true, ImportID: custImport, Rows: rows(
			aBill("B1"), aBill("B2", customer("C7")), aBill("B3", customer("C8")), aBill("B4", open("x"))),
			AssumeKeys: map[bulkimport.Kind][]string{bulkimport.KindCustomerAccounts: {"C7"}}},
	})
	require.NoError(t, err)
	require.Equal(t, []bulkimport.State{"created", "created", "to_fix", "to_fix"}, states(res))
	for _, r := range res.Rows {
		require.Empty(t, r.ID)
	}
	require.Empty(t, b.receivables.Store)
	require.Empty(t, b.payables.landed)
	require.Empty(t, b.ledger.lands)
	require.Empty(t, b.events.events)
}

func TestImportOpeningBills_ACommitHoldsToFixRowsAndEmitsOneEvent(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	res := commit(t, b, rows(
		aBill("B1"),
		billRow("P1", supplier("S1"), number("PB-1"), billDate("2026-03-01"), open("500")),
		aBill("B2", customer("C9")),
		aBill("B3", open("0"), billAmount("1\x00")),
		aBill("B1")))
	require.Equal(t, []bulkimport.State{"created", "created", "to_fix", "to_fix", "to_fix"}, states(res))
	require.Len(t, b.ledger.lands, 1)
	land := b.ledger.lands[0]
	require.Equal(t, map[string]string{"B1": res.Rows[0].ID, "P1": res.Rows[1].ID}, land.Claims)
	require.Equal(t, []string{"B2", "B3", "B1"}, heldKeys(land))
	require.Equal(t, &bulkimport.Ref{Kind: bulkimport.KindCustomerAccounts, SourceKey: "C9"}, land.Holds[0].WaitingFor)
	require.Nil(t, land.Holds[1].WaitingFor)
	require.Contains(t, res.Rows[3].Notes, completeness.Note{Field: "bill_amount", Code: "invalid_characters"},
		"the held copy loses the NUL: the row says so once")
	require.Len(t, res.Rows[3].Notes, 1)

	require.Len(t, b.events.events, 1)
	evt, ok := b.events.events[0].(integrationevents.OpeningBillsImportedV1)
	require.True(t, ok)
	require.Equal(t, integrationevents.TopicOpeningBillsImportedV1, evt.Topic())
	require.Equal(t, bulkimport.KindOpeningReceivables, evt.Kind)
	require.Equal(t, custTenant.String(), evt.TenantID)
	require.Equal(t, 2, evt.Created)
	require.Equal(t, 3, evt.Failed)
	require.Equal(t, []uuid.UUID{uuid.MustParse(res.Rows[0].ID)}, evt.ReceivableIDs)
	require.Equal(t, []uuid.UUID{uuid.MustParse(res.Rows[1].ID)}, evt.PayableIDs)
	require.Equal(t, custActor, evt.ActorMembershipID)
	require.False(t, evt.Retry)
}

func TestImportOpeningBills_ACommitWithoutACommandIDIsRefused(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	_, err := b.h.Handle(t.Context(), command.ImportOpeningBillsCommand{TenantID: custTenant, Actor: bulkimport.Actor{MembershipID: custActor},
		Request: bulkimport.LandingRequest[command.ImportOpeningBillRow]{ImportID: custImport, Rows: rows(aBill("B1"))}})
	require.ErrorIs(t, err, bulkimport.ErrCommandIDRequired)
	require.Zero(t, b.ledger.knownCalled)
}

func TestImportOpeningBills_RetryRefusesWithoutATransaction(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	_, err := b.h.Handle(t.Context(), command.ImportOpeningBillsCommand{TenantID: custTenant, Actor: bulkimport.Actor{MembershipID: custActor},
		Retry: true, Request: bulkimport.LandingRequest[command.ImportOpeningBillRow]{ImportID: custImport, Rows: rows(aBill("B1"))}})
	require.ErrorIs(t, err, pg.ErrNoActiveTx)
	require.Zero(t, b.ledger.knownCalled)
}

// A failure on either side fails the whole chunk: the caller's transaction rolls back every write.
func TestImportOpeningBills_AFailingSideFailsTheChunk(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	b.payables.failWith = errors.New("purchase refused")
	_, err := b.handle(t, false, rows(aBill("B1"), billRow("P1", supplier("S1"), number("PB-1"), billDate("2026-03-01"), open("5"))))
	require.ErrorContains(t, err, "purchase refused")
	require.Empty(t, b.ledger.lands)
	require.Empty(t, b.events.events)

	b = newBillsImport(t)
	b.ledger.landErr = fmt.Errorf("%w: key taken", bulkimport.ErrConflict)
	_, err = b.handle(t, false, rows(aBill("B1")))
	require.ErrorIs(t, err, bulkimport.ErrConflict, "a key another commit claimed meanwhile is the 409")
}

func TestImportOpeningBillRow_Label(t *testing.T) {
	t.Parallel()
	require.Equal(t, "INV-1", billRow("B", number(" INV-1 ")).Label())
	// never empty: Bill number is required only on a bill, which normaliseBill judges with the row's other faults
	require.NotEmpty(t, billRow("B").Label())
	require.NotEmpty(t, billRow("B", entry("Opening diff")).Label())
}

// A retry lands under the import that held its row: one naming none is refused before anything is read.
func TestImportOpeningBills_ARetryNamesItsImport(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	_, err := b.h.Handle(t.Context(), command.ImportOpeningBillsCommand{TenantID: custTenant, Actor: bulkimport.Actor{MembershipID: custActor},
		Retry: true, Request: bulkimport.LandingRequest[command.ImportOpeningBillRow]{Rows: rows(aBill("B1"))}})
	require.ErrorIs(t, err, bulkimport.ErrRetryWithoutImport)
	require.Zero(t, b.ledger.knownCalled)
}

// supplierKeys is the natural key of each bill, as Purchase's unique indexes key them.
func supplierKeys(bills []command.SupplierBill) []command.SupplierBillKey {
	out := make([]command.SupplierBillKey, len(bills))
	for i, b := range bills {
		out[i] = command.SupplierBillKey{SupplierID: b.SupplierID, Kind: b.Kind}
		if b.Kind == "bill" {
			out[i].Number, out[i].BillDate = b.Number, b.BillDate
		}
	}
	return out
}

// clashOf is the clashes_with reason naming field and the record.
func clashOf(field, recordID string) bulkimport.Reason {
	return bulkimport.Reason{Code: bulkimport.CodeClashesWith, Field: field, RecordID: recordID}
}

// One bill under two source keys posts once (final review I1): the MARG builder's `#2` suffix on a
// repeated key, in one chunk, is to fix and clashes with the earlier row's record; so is a second
// opening difference of one party.
func TestImportOpeningBills_ASecondKeyForOneBillInTheChunkClashes(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	supplierBill := func(key string) command.ImportOpeningBillRow {
		return billRow(key, supplier("S1"), number("PB-7"), billDate("2026-03-01"), open("1200"))
	}
	difference := func(key string) command.ImportOpeningBillRow {
		return billRow(key, customer("C1"), entry("Opening difference"), billDate("2026-12-09"), open("-250"))
	}
	res := commit(t, b, rows(aBill("B1"), aBill("B1#2", number("INV-B1")), supplierBill("P1"), supplierBill("P1#2"),
		difference("D1"), difference("D1#2"), aBill("B1-next-year", number("INV-B1"), billDate("2027-04-10"))))
	require.Equal(t, []bulkimport.State{"created", "to_fix", "created", "to_fix", "created", "to_fix", "to_fix"}, states(res))
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "bill_number", RecordID: res.Rows[0].ID,
		Ref: &bulkimport.Ref{Kind: bulkimport.KindOpeningReceivables, SourceKey: "B1"}}}, res.Rows[1].Reasons)
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "bill_number", RecordID: res.Rows[2].ID,
		Ref: &bulkimport.Ref{Kind: bulkimport.KindOpeningReceivables, SourceKey: "P1"}}}, res.Rows[3].Reasons)
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "entry", RecordID: res.Rows[4].ID,
		Ref: &bulkimport.Ref{Kind: bulkimport.KindOpeningReceivables, SourceKey: "D1"}}}, res.Rows[5].Reasons)
	require.Equal(t, []bulkimport.Reason{{Code: "invalid", Field: "bill_date"}}, res.Rows[6].Reasons,
		"a bill dated after the company's business day is not from the old books (M10)")
	require.Len(t, b.receivables.Store, 2, "the bill and the difference post once")
	require.Len(t, b.payables.landed, 1)
	land := b.ledger.lands[0]
	require.Equal(t, []string{"B1#2", "P1#2", "D1#2", "B1-next-year"}, heldKeys(land))
	require.Equal(t, res.Rows[0].ID, land.Holds[0].Reasons[0].RecordID, "the inbox holds the clash with its record")
}

// A re-export whose key for a bill changed (the source key drifted) lands nothing twice: each row is to
// fix and clashes with the record already posted, on a dry run too.
func TestImportOpeningBills_ADriftedSourceKeyClashesWithThePostedRecord(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	first := commit(t, b, rows(aBill("B1"),
		billRow("P1", supplier("S1"), number("PB-7"), billDate("2026-03-01"), open("1200")),
		billRow("D1", customer("C1"), entry("Opening difference"), billDate("2026-12-09"), open("-250"))))
	require.Equal(t, []bulkimport.State{"created", "created", "created"}, states(first))

	drifted := rows(aBill("B1-v2", number("INV-B1"), open("90")),
		billRow("P1-v2", supplier("S1"), number(" PB-7 "), billDate("2026-03-01"), open("1100")),
		billRow("D1-v2", customer("C1"), entry("Opening difference"), billDate("2026-12-10"), open("-300")),
		aBill("B2", number("INV-B1"), billDate("2026-04-11")))
	want := [][]bulkimport.Reason{
		{clashOf("bill_number", first.Rows[0].ID)}, {clashOf("bill_number", first.Rows[1].ID)}, {clashOf("entry", first.Rows[2].ID)}, nil,
	}
	b.importID = uuid.New()
	dry := b.run(t, true, drifted)
	require.Equal(t, []bulkimport.State{"to_fix", "to_fix", "to_fix", "created"}, states(dry))
	for i, w := range want {
		require.Equal(t, w, dry.Rows[i].Reasons, "dry run row %d", i)
	}

	again := commit(t, b, drifted)
	require.Equal(t, []bulkimport.State{"to_fix", "to_fix", "to_fix", "created"}, states(again), "another date is another bill")
	for i, w := range want {
		require.Equal(t, w, again.Rows[i].Reasons, "row %d", i)
	}
	require.Len(t, b.receivables.Store, 3, "nothing posted twice: B1, D1 and the new B2")
	require.Len(t, b.payables.landed, 1)
}

// racedReceivables reads no opening (the commit judged its rows before another commit posted them) and
// then meets the unique index on the write.
type racedReceivables struct {
	*openingreceivabletest.FakeRepository
}

func (racedReceivables) ListIDsByKey(context.Context, tenant.ID, []openingreceivable.Key) (map[openingreceivable.Key]openingreceivable.ID, error) {
	return map[openingreceivable.Key]openingreceivable.ID{}, nil
}

// A natural key another commit posted after the chunk was judged (the unique index's 23505, the
// repository's ErrDuplicate) is the import's 409: the chunk rolls back whole.
func TestImportOpeningBills_ANaturalKeyTakenMeanwhileIsAConflict(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	commit(t, b, rows(aBill("B1")))
	raced := racedReceivables{b.receivables}
	n := 100
	h := command.NewImportOpeningBillsHandler(&fakeTenantUoW{}, raced, b.accounts,
		fakeRules{rules: command.CreditRules{DefaultTermsDays: companyTerms}}, b.payables, b.ledger, b.events, allowAll{},
		func() time.Time { return custAt }, func() string { n++; return fmt.Sprintf("01923400-0000-7000-8000-0e0e%08d", n) }, uuid.New)
	_, err := h.Handle(t.Context(), command.ImportOpeningBillsCommand{TenantID: custTenant, Actor: bulkimport.Actor{MembershipID: custActor},
		CommandID: custCommand, Request: bulkimport.LandingRequest[command.ImportOpeningBillRow]{ImportID: uuid.New(), Rows: rows(aBill("B1-v2", number("INV-B1")))}})
	require.ErrorIs(t, err, bulkimport.ErrConflict)
	require.ErrorIs(t, err, openingreceivable.ErrDuplicate)
	require.Len(t, b.receivables.Store, 1)
}

// A bill is from the old books: one dated after the company's business day is invalid (M10). The
// business day is the company's, at its UTC offset.
func TestImportOpeningBills_ABillDateAfterTheBusinessDayIsInvalid(t *testing.T) {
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
			n := 0
			b.h = command.NewImportOpeningBillsHandler(&fakeTenantUoW{}, b.receivables, b.accounts,
				fakeRules{rules: command.CreditRules{DefaultTermsDays: companyTerms, OffsetMinutes: tc.offset}}, b.payables, b.ledger, b.events,
				allowAll{}, func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) },
				func() string { n++; return fmt.Sprintf("01923400-0000-7000-8000-0e0e%08d", n) }, uuid.New)
			res := commit(t, b, rows(aBill("B1", billDate(tc.date))))
			require.Equal(t, tc.want, res.Rows[0].State)
			if tc.want == bulkimport.StateToFix {
				require.Equal(t, []bulkimport.Reason{{Code: "invalid", Field: "bill_date"}}, res.Rows[0].Reasons)
			}
		})
	}
}
