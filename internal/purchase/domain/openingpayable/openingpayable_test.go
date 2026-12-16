package openingpayable_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"

	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
)

type opt func(*openingpayable.NewInput)

func date(s string) time.Time {
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return d
}

func billDate(s string) opt { return func(in *openingpayable.NewInput) { in.BillDate = date(s) } }
func dueOn(s string) opt    { return func(in *openingpayable.NewInput) { in.DueOn = date(s) } }
func terms(d int) opt       { return func(in *openingpayable.NewInput) { in.TermsDays = d } }
func open(p int64) opt      { return func(in *openingpayable.NewInput) { in.OpenPaise = p } }
func kind(k string) opt {
	return func(in *openingpayable.NewInput) { in.Kind = openingpayable.Kind(k) }
}
func number(n string) opt { return func(in *openingpayable.NewInput) { in.Number = n } }

func input(opts ...opt) openingpayable.NewInput {
	in := openingpayable.NewInput{
		ID:         "0193a1b2-0000-7000-8000-000000000001",
		TenantID:   "0193a1b2-0000-7000-8000-0000000000aa",
		SupplierID: "0193a1b2-0000-7000-8000-0000000000bb",
		Kind:       openingpayable.KindBill,
		Number:     "INV/25-26/0042",
		BillDate:   date("2026-03-01"),
		OpenPaise:  100000,
		ImportID:   "0193a1b2-0000-7000-8000-0000000000cc",
		Actor:      "0193a1b2-0000-7000-8000-0000000000dd",
		Now:        time.Date(2026, 4, 1, 9, 30, 0, 0, time.UTC),
	}
	for _, o := range opts {
		o(&in)
	}
	return in
}

func TestNew_DueDateDefaultsToBillDatePlusTerms(t *testing.T) {
	t.Parallel()
	r, err := openingpayable.New(input(billDate("2026-04-10"), terms(30), open(250000)))
	require.NoError(t, err)
	require.Equal(t, date("2026-05-10"), r.DueOn())
}

func TestNew_AGivenDueDateIsKept(t *testing.T) {
	t.Parallel()
	r, err := openingpayable.New(input(billDate("2026-04-10"), terms(30), dueOn("2026-04-25")))
	require.NoError(t, err)
	require.Equal(t, date("2026-04-25"), r.DueOn())
}

func TestNew_NegativeOpenIsACredit(t *testing.T) {
	t.Parallel()
	r, err := openingpayable.New(input(open(-250000)))
	require.NoError(t, err)
	require.True(t, r.IsCredit())

	owed, err := openingpayable.New(input(open(250000)))
	require.NoError(t, err)
	require.False(t, owed.IsCredit())
}

// A MARG bill may have no number (invoice type I; owner 2026-12-14): it lands incomplete, its number a
// gap the company fills in later, never made up. Only its source key protects it from a second posting.
func TestNew_ABillWithoutANumberIsIncomplete(t *testing.T) {
	t.Parallel()
	for _, blank := range []string{"", "   "} {
		r, err := openingpayable.New(input(kind("bill"), number(blank)))
		require.NoError(t, err)
		require.Empty(t, r.Number())
		require.False(t, r.Key().Unique(), "without a number only its source key protects it")
		require.Equal(t, completeness.GapsOf(completeness.KindOpeningPayable, []string{"bill_number"}), r.MissingFields())
	}
	numbered, err := openingpayable.New(input())
	require.NoError(t, err)
	require.Empty(t, numbered.MissingFields())
	voucher, err := openingpayable.New(onAccount(number("")))
	require.NoError(t, err)
	require.Empty(t, voucher.MissingFields(), "an on-account entry's number is optional, never a gap")
	diff, err := openingpayable.New(input(kind("difference"), number("")))
	require.NoError(t, err)
	require.Empty(t, diff.MissingFields())
	require.True(t, diff.Key().Unique(), "a difference is one per party")
}

func TestNew_ADifferenceNeedsNone(t *testing.T) {
	t.Parallel()
	r, err := openingpayable.New(input(kind("difference"), number("")))
	require.NoError(t, err)
	require.Equal(t, openingpayable.KindDifference, r.Kind())
	require.Empty(t, r.Number())
}

func TestNew_Refusals(t *testing.T) {
	t.Parallel()
	for name, o := range map[string]opt{
		"zero open":            open(0),
		"unknown kind":         kind("invoice"),
		"no bill date":         func(in *openingpayable.NewInput) { in.BillDate = time.Time{} },
		"due before the bill":  dueOn("2026-02-28"),
		"negative terms":       terms(-1),
		"terms over a year":    terms(366),
		"number too long":      number(strings.Repeat("9", openingpayable.MaxNumberChars+1)),
		"supplier not a uuid":  func(in *openingpayable.NewInput) { in.SupplierID = "supplier-1" },
		"import id not a uuid": func(in *openingpayable.NewInput) { in.ImportID = "" },
		"no author":            func(in *openingpayable.NewInput) { in.Actor = "" },
		"two authors":          func(in *openingpayable.NewInput) { in.OperatorPersonID = "0193a1b2-0000-7000-8000-0000000000ee" },
		"operator not a uuid":  func(in *openingpayable.NewInput) { in.Actor, in.OperatorPersonID = "", "op-1" },
		"no id":                func(in *openingpayable.NewInput) { in.ID = "" },
		"no tenant":            func(in *openingpayable.NewInput) { in.TenantID = "" },
		"no clock":             func(in *openingpayable.NewInput) { in.Now = time.Time{} },
	} {
		_, err := openingpayable.New(input(o))
		require.ErrorIs(t, err, openingpayable.ErrInvalid, name)
	}
}

func TestNew_KeepsTheImportedValues(t *testing.T) {
	t.Parallel()
	amount := int64(300000)
	in := input(number("  INV-7  "), func(in *openingpayable.NewInput) {
		in.BillAmountPaise = &amount
		in.BillDate = time.Date(2026, 3, 1, 18, 45, 0, 0, time.FixedZone("IST", 330*60))
	})
	r, err := openingpayable.New(in)
	require.NoError(t, err)
	require.Equal(t, "INV-7", r.Number())
	require.Equal(t, date("2026-03-01"), r.BillDate(), "a bill date is the calendar date as written")
	require.Equal(t, int64(100000), r.OpenPaise())
	require.NotNil(t, r.BillAmountPaise())
	amount = 1 // the caller's pointer never reaches inside
	require.Equal(t, int64(300000), *r.BillAmountPaise())
	require.Equal(t, in.ImportID, r.ImportID())
	require.Equal(t, in.Actor, r.CreatedBy())
	require.Equal(t, in.Now, r.CreatedAt())
}

func TestNew_StartsWithEverythingOpen(t *testing.T) {
	t.Parallel()
	p, err := openingpayable.New(input(open(250000)))
	require.NoError(t, err)
	require.Equal(t, int64(0), p.PaidPaise())
	require.Equal(t, int64(250000), p.OutstandingPaise())

	advance, err := openingpayable.New(input(open(-40000)))
	require.NoError(t, err)
	require.Equal(t, int64(-40000), advance.OutstandingPaise(), "an advance paid stands to the company's credit")
}

func TestApplyPayment_TakesOffWhatIsOwed(t *testing.T) {
	t.Parallel()
	p, err := openingpayable.New(input(open(250000)))
	require.NoError(t, err)
	later := time.Date(2026, 5, 2, 10, 0, 0, 0, time.UTC)
	require.NoError(t, p.ApplyPayment(100000, later))
	require.NoError(t, p.ApplyPayment(150000, later))
	require.Equal(t, int64(250000), p.PaidPaise())
	require.Equal(t, int64(0), p.OutstandingPaise())
	require.Equal(t, int64(250000), p.OpenPaise(), "the imported open amount never changes")
	require.Equal(t, int64(2), p.Version())
	require.Equal(t, later, p.UpdatedAt())
}

func TestApplyPayment_Refusals(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 2, 10, 0, 0, 0, time.UTC)
	p, err := openingpayable.New(input(open(250000)))
	require.NoError(t, err)
	require.ErrorIs(t, p.ApplyPayment(250001, now), openingpayable.ErrExceedsOutstanding)
	require.ErrorIs(t, p.ApplyPayment(0, now), openingpayable.ErrInvalid)
	require.ErrorIs(t, p.ApplyPayment(-5, now), openingpayable.ErrInvalid)
	require.Equal(t, int64(250000), p.OutstandingPaise(), "a refused payment moves nothing")

	advance, err := openingpayable.New(input(open(-40000)))
	require.NoError(t, err)
	require.ErrorIs(t, advance.ApplyPayment(100, now), creditapplication.ErrTargetNotOpen, "an advance owes nothing to pay")
}

// An import LeadKart staff run inside the company's operator scope has no membership there: the entry
// names the operator's person instead (ADR 0080's creator rule; preflight H1).
func TestNew_AStaffImportNamesTheOperator(t *testing.T) {
	t.Parallel()
	r, err := openingpayable.New(input(func(in *openingpayable.NewInput) {
		in.Actor, in.OperatorPersonID = "", "0193a1b2-0000-7000-8000-0000000000ee"
	}))
	require.NoError(t, err)
	require.Empty(t, r.CreatedBy())
	require.Equal(t, "0193a1b2-0000-7000-8000-0000000000ee", r.OperatorPersonID())
}

// onAccount is an on-account payment to a supplier: money the company paid that the old books never set
// against a bill (MARG's `*` bill, invoice type O; owner 2026-12-14).
func onAccount(opts ...opt) openingpayable.NewInput {
	return input(append([]opt{kind("on_account"), number("PMT/0007"), open(-50000)}, opts...)...)
}

func TestNew_AnOnAccountPaymentIsACreditNeverDue(t *testing.T) {
	t.Parallel()
	require.True(t, openingpayable.KindOnAccount.IsValid())
	p, err := openingpayable.New(onAccount(billDate("2026-03-05")))
	require.NoError(t, err)
	require.Equal(t, openingpayable.KindOnAccount, p.Kind())
	require.Equal(t, "PMT/0007", p.Number())
	require.True(t, p.IsCredit())
	require.Equal(t, int64(-50000), p.OutstandingPaise())
	require.Equal(t, date("2026-03-05"), p.DueOn(), "never due: its due date is its own date")
	require.Zero(t, p.TermsDays())
	require.Nil(t, p.BillAmountPaise())
}

func TestNew_AnOnAccountPaymentMayHaveNoNumber(t *testing.T) {
	t.Parallel()
	p, err := openingpayable.New(onAccount(number("")))
	require.NoError(t, err)
	require.Empty(t, p.Number())
	require.False(t, p.Key().Unique(), "without a number only its source key protects it")

	numbered, err := openingpayable.New(onAccount())
	require.NoError(t, err)
	require.True(t, numbered.Key().Unique())
	bill, err := openingpayable.New(input())
	require.NoError(t, err)
	require.True(t, bill.Key().Unique())
}

func TestNew_OnAccountRefusals(t *testing.T) {
	t.Parallel()
	amount := int64(100)
	for name, o := range map[string]opt{
		"zero open":         open(0),
		"positive open":     open(1),
		"a due date":        dueOn("2026-04-01"),
		"credit terms":      terms(30),
		"a bill amount":     func(in *openingpayable.NewInput) { in.BillAmountPaise = &amount },
		"a number too long": number(strings.Repeat("9", openingpayable.MaxNumberChars+1)),
		"no date":           func(in *openingpayable.NewInput) { in.BillDate = time.Time{} },
	} {
		_, err := openingpayable.New(onAccount(o))
		require.ErrorIs(t, err, openingpayable.ErrInvalid, name)
	}
}

// A payment is never set against an on-account entry: it is a credit on the supplier's account, a source
// of credit, never a target.
func TestApplyPayment_RefusesAnOnAccountEntry(t *testing.T) {
	t.Parallel()
	p, err := openingpayable.New(onAccount())
	require.NoError(t, err)
	require.ErrorIs(t, p.ApplyPayment(100, date("2026-04-01")), creditapplication.ErrTargetNotOpen)
	require.Zero(t, p.PaidPaise())
	require.Equal(t, int64(-50000), p.OutstandingPaise())
}

// A bill imported without its number is filled once (owner 2026-12-14): the number is trimmed and held to
// the import's rules; the same number again changes nothing; another is refused as already set (a number
// is the old books' history, never changed); only a bill's number is filled.
func TestFillNumber_FillsABillsMissingNumberOnce(t *testing.T) {
	t.Parallel()
	at := date("2026-12-14")
	p, err := openingpayable.New(input(kind("bill"), number("")))
	require.NoError(t, err)
	v := p.Version()
	changed, err := p.FillNumber("  INV-7 ", at)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "INV-7", p.Number())
	require.Empty(t, p.MissingFields())
	require.True(t, p.Key().Unique())
	require.Equal(t, v+1, p.Version())
	require.Equal(t, at, p.UpdatedAt())

	changed, err = p.FillNumber("INV-7", at.AddDate(0, 0, 1))
	require.NoError(t, err)
	require.False(t, changed, "the same number again changes nothing")
	require.Equal(t, v+1, p.Version())
	_, err = p.FillNumber("INV-8", at)
	require.ErrorIs(t, err, completeness.ErrAlreadySet)
	set, ok := errors.AsType[*completeness.AlreadySetError](err)
	require.True(t, ok)
	require.Equal(t, &completeness.AlreadySetError{Kind: completeness.KindOpeningPayable, Fields: []string{"bill_number"}}, set)

	for name, bad := range map[string]string{"empty": "", "blank": "   ", "over 100": strings.Repeat("9", 101), "a NUL": "INV\x00"} {
		blank, err := openingpayable.New(input(kind("bill"), number("")))
		require.NoError(t, err)
		_, err = blank.FillNumber(bad, at)
		require.ErrorIs(t, err, openingpayable.ErrInvalid, name)
		require.Empty(t, blank.Number(), name)
	}
	for _, in := range []openingpayable.NewInput{input(kind("difference"), number("")), onAccount(number(""))} {
		o, err := openingpayable.New(in)
		require.NoError(t, err)
		_, err = o.FillNumber("X-1", at)
		require.ErrorIs(t, err, openingpayable.ErrNotABill, string(in.Kind))
	}
}

// An opening credit (open below zero: an on-account payment, or a negative bill or difference) is a source:
// using it raises its outstanding toward zero and counts what was applied; restoring undoes that. What owes
// is no source.
func TestOpeningPayable_CreditUseAndRestore(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	for name, in := range map[string]openingpayable.NewInput{
		"on account":       onAccount(open(-10000)),
		"a negative bill":  input(open(-10000)),
		"a negative diff.": input(kind("difference"), number(""), open(-10000)),
	} {
		c, err := openingpayable.New(in)
		require.NoError(t, err, name)
		c.PullEvents()
		require.NoError(t, c.UseCredit(4000, at), name)
		require.EqualValues(t, -6000, c.OutstandingPaise(), name)
		require.EqualValues(t, 4000, c.AppliedPaise(), name)
		require.EqualValues(t, 1, c.Version(), name)
		require.Equal(t, at, c.UpdatedAt(), name)
		require.ErrorIs(t, c.UseCredit(6001, at), creditapplication.ErrExceedsCredit, name)
		require.ErrorIs(t, c.UseCredit(0, at), openingpayable.ErrInvalid, name)
		require.ErrorIs(t, c.RestoreCredit(4001, at), openingpayable.ErrInvalid, "more than was applied: "+name)
		require.NoError(t, c.RestoreCredit(4000, at), name)
		require.EqualValues(t, -10000, c.OutstandingPaise(), name)
		require.Zero(t, c.AppliedPaise(), name)
		require.Equal(t, c.OpenPaise()-c.PaidPaise()+c.AppliedPaise(), c.OutstandingPaise(), "adds up: "+name)
		require.NoError(t, c.UseCredit(10000, at), "the whole credit: "+name)
		require.ErrorIs(t, c.UseCredit(1, at), creditapplication.ErrSourceNotCredit, "nothing left: "+name)
		require.Empty(t, c.PullEvents(), "the application records the fact: "+name)
	}

	owed, err := openingpayable.New(input(open(5000)))
	require.NoError(t, err)
	require.ErrorIs(t, owed.UseCredit(1, at), creditapplication.ErrSourceNotCredit)
	require.EqualValues(t, 5000, owed.OutstandingPaise())

	stored := openingpayable.UnmarshalFromDB(openingpayable.Snapshot{ID: "0193a1b2-0000-7000-8000-000000000001", Kind: openingpayable.KindOnAccount,
		OpenPaise: -10000, AppliedPaise: 3000, OutstandingPaise: -7000})
	require.EqualValues(t, 3000, stored.AppliedPaise())
}

// Only an opening bill or difference that still owes is a target: an on-account entry, a negative bill and
// one paid in full are not open.
func TestOpeningPayable_ApplyPaymentRefusesWhatIsNotOpen(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	paid, err := openingpayable.New(input(open(5000)))
	require.NoError(t, err)
	require.NoError(t, paid.ApplyPayment(5000, at))
	negative, err := openingpayable.New(input(open(-5000)))
	require.NoError(t, err)
	onAcc, err := openingpayable.New(onAccount())
	require.NoError(t, err)
	for name, o := range map[string]*openingpayable.OpeningPayable{"on_account kind": onAcc, "negative bill": negative, "outstanding 0": paid} {
		before := o.OutstandingPaise()
		require.ErrorIs(t, o.ApplyPayment(100, at), creditapplication.ErrTargetNotOpen, name)
		require.Equal(t, before, o.OutstandingPaise(), name)
	}
}

func TestOpeningPayable_ReversePayment(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	o, err := openingpayable.New(input(open(5000)))
	require.NoError(t, err)
	require.NoError(t, o.ApplyPayment(3000, at))
	require.NoError(t, o.ApplyPayment(2000, at), "settled by something else since")
	require.NoError(t, o.ReversePayment(3000, at))
	require.EqualValues(t, 2000, o.PaidPaise())
	require.EqualValues(t, 3000, o.OutstandingPaise())
	require.ErrorIs(t, o.ReversePayment(2001, at), openingpayable.ErrInvalid, "more than was paid")
	require.ErrorIs(t, o.ReversePayment(0, at), openingpayable.ErrInvalid)
	require.EqualValues(t, 2000, o.PaidPaise())
}

// An entry's Balance is what a settlement reads of it, and its CheckPayment ApplyPayment's refusal, decided without
// a move: not open first, then the amount.
func TestBalance_IsWhatASettlementReadsAndChecksThePayment(t *testing.T) {
	t.Parallel()
	p, err := openingpayable.New(input(open(250000)))
	require.NoError(t, err)
	bal := p.Balance()
	require.Equal(t, openingpayable.Balance{ID: p.ID(), Kind: p.Kind(), OpenPaise: 250000, BillDate: p.BillDate(), Outstanding: 250000}, bal)
	require.False(t, bal.IsCredit())
	require.NoError(t, bal.CheckPayment(250000))
	require.ErrorIs(t, bal.CheckPayment(250001), openingpayable.ErrExceedsOutstanding)
	require.ErrorIs(t, bal.CheckPayment(0), openingpayable.ErrInvalid)
	require.Equal(t, int64(250000), p.OutstandingPaise())
	require.Zero(t, p.Version(), "a check moves nothing")

	advance, err := openingpayable.New(input(open(-40000)))
	require.NoError(t, err)
	require.True(t, advance.Balance().IsCredit())
	require.ErrorIs(t, advance.Balance().CheckPayment(0), creditapplication.ErrTargetNotOpen, "not open answers before the amount")
}
