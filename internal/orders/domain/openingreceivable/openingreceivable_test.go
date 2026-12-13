package openingreceivable_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"

	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
)

type opt func(*openingreceivable.NewInput)

func date(s string) time.Time {
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return d
}

func billDate(s string) opt { return func(in *openingreceivable.NewInput) { in.BillDate = date(s) } }
func dueOn(s string) opt    { return func(in *openingreceivable.NewInput) { in.DueOn = date(s) } }
func terms(d int) opt       { return func(in *openingreceivable.NewInput) { in.TermsDays = d } }
func open(p int64) opt      { return func(in *openingreceivable.NewInput) { in.OpenPaise = p } }
func kind(k string) opt {
	return func(in *openingreceivable.NewInput) { in.Kind = openingreceivable.Kind(k) }
}
func number(n string) opt { return func(in *openingreceivable.NewInput) { in.Number = n } }

func input(opts ...opt) openingreceivable.NewInput {
	in := openingreceivable.NewInput{
		ID:             "0193a1b2-0000-7000-8000-000000000001",
		TenantID:       "0193a1b2-0000-7000-8000-0000000000aa",
		CustomerLeadID: "0193a1b2-0000-7000-8000-0000000000bb",
		Kind:           openingreceivable.KindBill,
		Number:         "INV/25-26/0042",
		BillDate:       date("2026-03-01"),
		OpenPaise:      100000,
		ImportID:       "0193a1b2-0000-7000-8000-0000000000cc",
		Actor:          "0193a1b2-0000-7000-8000-0000000000dd",
		Now:            time.Date(2026, 4, 1, 9, 30, 0, 0, time.UTC),
	}
	for _, o := range opts {
		o(&in)
	}
	return in
}

func TestNew_DueDateDefaultsToBillDatePlusTerms(t *testing.T) {
	t.Parallel()
	r, err := openingreceivable.New(input(billDate("2026-04-10"), terms(30), open(250000)))
	require.NoError(t, err)
	require.Equal(t, date("2026-05-10"), r.DueOn())
}

func TestNew_AGivenDueDateIsKept(t *testing.T) {
	t.Parallel()
	r, err := openingreceivable.New(input(billDate("2026-04-10"), terms(30), dueOn("2026-04-25")))
	require.NoError(t, err)
	require.Equal(t, date("2026-04-25"), r.DueOn())
}

func TestNew_NegativeOpenIsACredit(t *testing.T) {
	t.Parallel()
	r, err := openingreceivable.New(input(open(-250000)))
	require.NoError(t, err)
	require.True(t, r.IsCredit())

	owed, err := openingreceivable.New(input(open(250000)))
	require.NoError(t, err)
	require.False(t, owed.IsCredit())
}

// A MARG bill may have no number (invoice type I; owner 2026-12-14): it lands incomplete, its number a
// gap the company fills in later, never made up. Only its source key protects it from a second posting.
func TestNew_ABillWithoutANumberIsIncomplete(t *testing.T) {
	t.Parallel()
	for _, blank := range []string{"", "   "} {
		r, err := openingreceivable.New(input(kind("bill"), number(blank)))
		require.NoError(t, err)
		require.Empty(t, r.Number())
		require.False(t, r.Key().Unique(), "without a number only its source key protects it")
		require.Equal(t, completeness.GapsOf(completeness.KindOpeningReceivable, []string{"bill_number"}), r.MissingFields())
	}
	numbered, err := openingreceivable.New(input())
	require.NoError(t, err)
	require.Empty(t, numbered.MissingFields())
	voucher, err := openingreceivable.New(onAccount(number("")))
	require.NoError(t, err)
	require.Empty(t, voucher.MissingFields(), "an on-account entry's number is optional, never a gap")
	diff, err := openingreceivable.New(input(kind("difference"), number("")))
	require.NoError(t, err)
	require.Empty(t, diff.MissingFields())
	require.True(t, diff.Key().Unique(), "a difference is one per party")
}

func TestNew_ADifferenceNeedsNone(t *testing.T) {
	t.Parallel()
	r, err := openingreceivable.New(input(kind("difference"), number("")))
	require.NoError(t, err)
	require.Equal(t, openingreceivable.KindDifference, r.Kind())
	require.Empty(t, r.Number())
}

func TestNew_Refusals(t *testing.T) {
	t.Parallel()
	for name, o := range map[string]opt{
		"zero open":            open(0),
		"unknown kind":         kind("invoice"),
		"no bill date":         func(in *openingreceivable.NewInput) { in.BillDate = time.Time{} },
		"due before the bill":  dueOn("2026-02-28"),
		"negative terms":       terms(-1),
		"terms over a year":    terms(366),
		"number too long":      number(strings.Repeat("9", openingreceivable.MaxNumberChars+1)),
		"customer not a uuid":  func(in *openingreceivable.NewInput) { in.CustomerLeadID = "lead-1" },
		"import id not a uuid": func(in *openingreceivable.NewInput) { in.ImportID = "" },
		"no author":            func(in *openingreceivable.NewInput) { in.Actor = "" },
		"two authors":          func(in *openingreceivable.NewInput) { in.OperatorPersonID = "0193a1b2-0000-7000-8000-0000000000ee" },
		"operator not a uuid":  func(in *openingreceivable.NewInput) { in.Actor, in.OperatorPersonID = "", "op-1" },
		"no id":                func(in *openingreceivable.NewInput) { in.ID = "" },
		"no tenant":            func(in *openingreceivable.NewInput) { in.TenantID = "" },
		"no clock":             func(in *openingreceivable.NewInput) { in.Now = time.Time{} },
	} {
		_, err := openingreceivable.New(input(o))
		require.ErrorIs(t, err, openingreceivable.ErrInvalid, name)
	}
}

func TestNew_KeepsTheImportedValues(t *testing.T) {
	t.Parallel()
	amount := int64(300000)
	in := input(number("  INV-7  "), func(in *openingreceivable.NewInput) {
		in.BillAmountPaise = &amount
		in.BillDate = time.Date(2026, 3, 1, 18, 45, 0, 0, time.FixedZone("IST", 330*60))
	})
	r, err := openingreceivable.New(in)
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

// An import LeadKart staff run inside the company's operator scope has no membership there: the entry
// names the operator's person instead (ADR 0080's creator rule; preflight H1).
func TestNew_AStaffImportNamesTheOperator(t *testing.T) {
	t.Parallel()
	r, err := openingreceivable.New(input(func(in *openingreceivable.NewInput) {
		in.Actor, in.OperatorPersonID = "", "0193a1b2-0000-7000-8000-0000000000ee"
	}))
	require.NoError(t, err)
	require.Empty(t, r.CreatedBy())
	require.Equal(t, "0193a1b2-0000-7000-8000-0000000000ee", r.OperatorPersonID())
}

func importOrigin(t *testing.T) bulkimport.Origin {
	t.Helper()
	o, err := bulkimport.NewOrigin(uuid.MustParse("0193a1b2-0000-7000-8000-0000000000cc"), "B1")
	require.NoError(t, err)
	return o
}

// Both factories record the entry registered, the import's carrying its origin; the import's entry is
// stamped with its import, whatever the input said.
func TestFactories_RecordRegistered(t *testing.T) {
	t.Parallel()
	by := openingreceivable.New
	manual, err := by(input(open(250000)))
	require.NoError(t, err)
	got := manual.PullEvents()
	require.Len(t, got, 1)
	require.Equal(t, openingreceivable.SourceManual, got[0].Source)
	require.Equal(t, int64(250000), got[0].OpenPaise)
	require.Empty(t, manual.PullEvents(), "pulled once")

	origin := importOrigin(t)
	in := input(open(-500))
	in.ImportID = "0193a1b2-0000-7000-8000-0000000000ee"
	imported, err := openingreceivable.NewImported(in, origin)
	require.NoError(t, err)
	require.Equal(t, origin, imported.Origin())
	require.Equal(t, origin.ImportID.String(), imported.ImportID())
	ev := imported.PullEvents()
	require.Equal(t, []openingreceivable.Registered{{TenantID: imported.TenantID(), ReceivableID: imported.ID(), LeadID: imported.CustomerLeadID(),
		OpenPaise: -500, Source: openingreceivable.SourceImport, Origin: origin}}, ev)
}

func TestNewImported_RefusesAMissingOrigin(t *testing.T) {
	t.Parallel()
	_, err := openingreceivable.NewImported(input(), bulkimport.Origin{})
	require.ErrorIs(t, err, openingreceivable.ErrInvalid)
}

// onAccount is a customer's on-account receipt: money it paid that the old books never set against a bill
// (MARG's `*` bill, invoice type O; owner 2026-12-14).
func onAccount(opts ...opt) openingreceivable.NewInput {
	return input(append([]opt{kind("on_account"), number("RCPT/0007"), open(-50000)}, opts...)...)
}

func TestNew_AnOnAccountReceiptIsACreditNeverDue(t *testing.T) {
	t.Parallel()
	require.True(t, openingreceivable.KindOnAccount.IsValid())
	r, err := openingreceivable.New(onAccount(billDate("2026-03-05")))
	require.NoError(t, err)
	require.Equal(t, openingreceivable.KindOnAccount, r.Kind())
	require.Equal(t, "RCPT/0007", r.Number())
	require.True(t, r.IsCredit())
	require.Equal(t, date("2026-03-05"), r.DueOn(), "never due: its due date is its own date")
	require.Zero(t, r.TermsDays())
	require.Nil(t, r.BillAmountPaise())
}

func TestNew_AnOnAccountReceiptMayHaveNoNumber(t *testing.T) {
	t.Parallel()
	r, err := openingreceivable.New(onAccount(number("")))
	require.NoError(t, err)
	require.Empty(t, r.Number())
	require.False(t, r.Key().Unique(), "without a number only its source key protects it")

	numbered, err := openingreceivable.New(onAccount())
	require.NoError(t, err)
	require.True(t, numbered.Key().Unique())
	bill, err := openingreceivable.New(input())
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
		"a bill amount":     func(in *openingreceivable.NewInput) { in.BillAmountPaise = &amount },
		"a number too long": number(strings.Repeat("9", openingreceivable.MaxNumberChars+1)),
		"no date":           func(in *openingreceivable.NewInput) { in.BillDate = time.Time{} },
	} {
		_, err := openingreceivable.New(onAccount(o))
		require.ErrorIs(t, err, openingreceivable.ErrInvalid, name)
	}
}

// A payment is never allocated to an on-account entry: it is a credit on the customer's account (applying
// it to a bill after the cut-over is a later feature). A bill, a difference and an opening credit take one.
func TestCanTakePayment_RefusesAnOnAccountEntry(t *testing.T) {
	t.Parallel()
	r, err := openingreceivable.New(onAccount())
	require.NoError(t, err)
	require.ErrorIs(t, r.CanTakePayment(), openingreceivable.ErrOnAccount)
	for _, in := range []openingreceivable.NewInput{input(), input(open(-500)), input(kind("difference"), number(""))} {
		o, err := openingreceivable.New(in)
		require.NoError(t, err)
		require.NoError(t, o.CanTakePayment())
	}
}

// A bill imported without its number is filled once (owner 2026-12-14): the number is trimmed and held to
// the import's rules; the same number again changes nothing; another is refused as already set (a number
// is the old books' history, never changed); only a bill's number is filled.
func TestFillNumber_FillsABillsMissingNumberOnce(t *testing.T) {
	t.Parallel()
	r, err := openingreceivable.New(input(kind("bill"), number("")))
	require.NoError(t, err)
	changed, err := r.FillNumber("  INV-7 ")
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "INV-7", r.Number())
	require.Empty(t, r.MissingFields())
	require.True(t, r.Key().Unique())

	changed, err = r.FillNumber("INV-7")
	require.NoError(t, err)
	require.False(t, changed, "the same number again changes nothing")
	_, err = r.FillNumber("INV-8")
	require.ErrorIs(t, err, completeness.ErrAlreadySet)
	set, ok := errors.AsType[*completeness.AlreadySetError](err)
	require.True(t, ok)
	require.Equal(t, &completeness.AlreadySetError{Kind: completeness.KindOpeningReceivable, Fields: []string{"bill_number"}}, set)

	for name, bad := range map[string]string{"empty": "", "blank": "   ", "over 100": strings.Repeat("9", 101), "a NUL": "INV\x00"} {
		blank, err := openingreceivable.New(input(kind("bill"), number("")))
		require.NoError(t, err)
		_, err = blank.FillNumber(bad)
		require.ErrorIs(t, err, openingreceivable.ErrInvalid, name)
		require.Empty(t, blank.Number(), name)
	}
	for _, in := range []openingreceivable.NewInput{input(kind("difference"), number("")), onAccount(number(""))} {
		o, err := openingreceivable.New(in)
		require.NoError(t, err)
		_, err = o.FillNumber("X-1")
		require.ErrorIs(t, err, openingreceivable.ErrNotABill, string(in.Kind))
	}
}
