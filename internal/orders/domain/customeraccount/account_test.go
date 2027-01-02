package customeraccount_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
)

func day(s string) time.Time {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		panic(err)
	}
	return t
}

func ptr[T any](v T) *T { return &v }

func newAccount(t *testing.T) *customeraccount.Account {
	t.Helper()
	a, err := customeraccount.NewAccount("t1", "l1")
	require.NoError(t, err)
	return a
}

func TestNewAccount_RequiresItsKey(t *testing.T) {
	t.Parallel()
	_, err := customeraccount.NewAccount("", "l1")
	require.ErrorIs(t, err, customeraccount.ErrInvalid)
	_, err = customeraccount.NewAccount("t1", "")
	require.ErrorIs(t, err, customeraccount.ErrInvalid)
}

func TestInitial_IsAllDefaults(t *testing.T) {
	t.Parallel()
	a := newAccount(t)
	require.Nil(t, a.TermsDays())
	require.Nil(t, a.LimitPaise())
	require.Equal(t, customeraccount.HoldAuto, a.Hold())
	require.Zero(t, a.Version())
}

func TestChange(t *testing.T) {
	t.Parallel()
	now := day("2026-11-30")
	tests := []struct {
		name    string
		in      customeraccount.ChangeInput
		wantErr bool
	}{
		{"terms limit and hold", customeraccount.ChangeInput{TermsDays: ptr(60), LimitPaise: ptr(int64(500000)), Hold: customeraccount.HoldOn, HoldReason: "disputed", Reason: "agreed with owner", By: "m1", Now: now}, false},
		{"defaults restored", customeraccount.ChangeInput{Hold: customeraccount.HoldAuto, Reason: "back to default", By: "m1", Now: now}, false},
		{"reason required", customeraccount.ChangeInput{Hold: customeraccount.HoldAuto, Reason: "  ", By: "m1", Now: now}, true},
		{"terms out of range", customeraccount.ChangeInput{TermsDays: ptr(366), Hold: customeraccount.HoldAuto, Reason: "x", By: "m1", Now: now}, true},
		{"negative limit", customeraccount.ChangeInput{LimitPaise: ptr(int64(-1)), Hold: customeraccount.HoldAuto, Reason: "x", By: "m1", Now: now}, true},
		{"unknown hold", customeraccount.ChangeInput{Hold: "frozen", Reason: "x", By: "m1", Now: now}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := newAccount(t)
			err := a.Change(tc.in)
			if tc.wantErr {
				require.ErrorIs(t, err, customeraccount.ErrInvalid)
				require.Zero(t, a.Version(), "a refused change leaves the account untouched")
				return
			}
			require.NoError(t, err)
			require.EqualValues(t, 1, a.Version())
			require.Len(t, a.PullChanges(), 1)
			require.Empty(t, a.PullChanges(), "the change is drained once")
		})
	}
}

func gate(acc *customeraccount.Account, mut func(*customeraccount.GateInput)) customeraccount.Decision {
	in := customeraccount.GateInput{
		Enabled: true, Enforcement: "block", DefaultLimitPaise: 100000, BlockOnOverdue: true,
		Account: acc, ExposurePaise: 40000, OrderTotalPaise: 50000,
	}
	if mut != nil {
		mut(&in)
	}
	return customeraccount.Evaluate(in)
}

func TestEvaluate(t *testing.T) {
	t.Parallel()
	acc := newAccount(t)
	tests := []struct {
		name        string
		mut         func(*customeraccount.GateInput)
		wantReasons []customeraccount.Reason
		wantBlocked bool
		wantWarn    bool
	}{
		{"within the limit", nil, nil, false, false},
		{"credit off never holds", func(in *customeraccount.GateInput) { in.Enabled = false; in.ExposurePaise = 1 << 40 }, nil, false, false},
		{"over the limit blocks", func(in *customeraccount.GateInput) { in.ExposurePaise = 60000 }, []customeraccount.Reason{customeraccount.ReasonOverLimit}, true, false},
		{"exactly the limit passes", func(in *customeraccount.GateInput) { in.ExposurePaise = 50000 }, nil, false, false},
		{"limit 0 means no limit", func(in *customeraccount.GateInput) { in.DefaultLimitPaise = 0; in.ExposurePaise = 1 << 40 }, nil, false, false},
		{"warn mode warns and does not block", func(in *customeraccount.GateInput) { in.Enforcement = "warn"; in.ExposurePaise = 60000 }, []customeraccount.Reason{customeraccount.ReasonOverLimit}, false, true},
		{"overdue past the cutoff", func(in *customeraccount.GateInput) { in.OverduePaise = 1 }, []customeraccount.Reason{customeraccount.ReasonOverdue}, true, false},
		{"nothing past the cutoff (grace is in the cutoff the reader is asked for)", func(in *customeraccount.GateInput) { in.OverduePaise = 0 }, nil, false, false},
		{"overdue ignored when the rule is off", func(in *customeraccount.GateInput) { in.OverduePaise = 1; in.BlockOnOverdue = false }, nil, false, false},
		{"both reasons", func(in *customeraccount.GateInput) { in.ExposurePaise = 60000; in.OverduePaise = 1 }, []customeraccount.Reason{customeraccount.ReasonOverLimit, customeraccount.ReasonOverdue}, true, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := gate(acc, tc.mut)
			require.Equal(t, tc.wantReasons, d.Reasons)
			require.Equal(t, tc.wantBlocked, d.Blocked)
			require.Equal(t, tc.wantWarn, d.Warned)
		})
	}
}

// The overdue hold counts the customer's credit to apply (plan 2 Task 12): credit that stands to the customer covers
// the overdue part, so the hold blocks only when what is overdue is more than that credit.
func TestEvaluate_OverdueHeldOnlyBeyondTheCreditToApply(t *testing.T) {
	t.Parallel()
	acc := newAccount(t)
	for _, tc := range []struct {
		name        string
		credit      int64
		wantReasons []customeraccount.Reason
	}{
		{"overdue covered exactly by the credit", 5000, nil},
		{"overdue one paisa beyond the credit", 4999, []customeraccount.Reason{customeraccount.ReasonOverdue}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := gate(acc, func(in *customeraccount.GateInput) { in.OverduePaise, in.CreditToApplyPaise = 5000, tc.credit })
			require.Equal(t, tc.wantReasons, d.Reasons)
			require.Equal(t, tc.wantReasons != nil, d.Blocked)
		})
	}
}

// The limit is judged net (plan 2 Task 12): the exposure is the open bills gross plus the unbilled orders, less the
// credit to apply.
func TestEvaluate_LimitIsJudgedNet(t *testing.T) {
	t.Parallel()
	acc := newAccount(t)
	for _, tc := range []struct {
		name        string
		credit      int64
		wantReasons []customeraccount.Reason
	}{
		{"90,000 owed less 30,000 credit plus a 20,000 order is the 80,000 limit", 30000, nil},
		{"one paisa less credit is over the limit", 29999, []customeraccount.Reason{customeraccount.ReasonOverLimit}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := customeraccount.Exposure{ReceivablePaise: 90000, CreditToApplyPaise: tc.credit}
			d := gate(acc, func(in *customeraccount.GateInput) {
				in.DefaultLimitPaise, in.OrderTotalPaise, in.ExposurePaise, in.CreditToApplyPaise = 80000, 20000, ex.TotalPaise(), ex.CreditToApplyPaise
			})
			require.Equal(t, tc.wantReasons, d.Reasons)
			require.Equal(t, 90000-tc.credit, d.ExposurePaise, "the decision answers the net exposure")
		})
	}
}

func TestEvaluate_AccountOverridesAndHold(t *testing.T) {
	t.Parallel()
	mk := func(in customeraccount.ChangeInput) *customeraccount.Account {
		a := newAccount(t)
		in.Reason, in.By, in.Now = "x", "m1", day("2026-11-30")
		require.NoError(t, a.Change(in))
		return a
	}
	// the customer's own limit beats the company default
	d := gate(mk(customeraccount.ChangeInput{LimitPaise: ptr(int64(200000)), Hold: customeraccount.HoldAuto}), func(in *customeraccount.GateInput) { in.ExposurePaise = 60000 })
	require.False(t, d.Blocked)
	// a manual hold holds whatever the numbers say, and it holds even with credit rules in warn mode
	d = gate(mk(customeraccount.ChangeInput{Hold: customeraccount.HoldOn}), func(in *customeraccount.GateInput) { in.Enforcement = "warn" })
	require.Equal(t, []customeraccount.Reason{customeraccount.ReasonOnHold}, d.Reasons)
	require.True(t, d.Blocked)
	// "off" is never held, not even when over the limit
	d = gate(mk(customeraccount.ChangeInput{Hold: customeraccount.HoldOff}), func(in *customeraccount.GateInput) { in.ExposurePaise = 1 << 40 })
	require.Empty(t, d.Reasons)
	require.False(t, d.Blocked)
}

func TestResolveTerms(t *testing.T) {
	t.Parallel()
	acc := newAccount(t)
	require.Equal(t, 30, customeraccount.ResolveTerms(nil, acc, 30))
	require.NoError(t, acc.Change(customeraccount.ChangeInput{TermsDays: ptr(60), Hold: customeraccount.HoldAuto, Reason: "x", By: "m", Now: day("2026-11-30")}))
	require.Equal(t, 60, customeraccount.ResolveTerms(nil, acc, 30))
	require.Equal(t, 90, customeraccount.ResolveTerms(ptr(90), acc, 30), "the order's own terms win")
}

// A customer's own terms, else the company default: the one rule an order and an imported opening
// bill resolve terms by.
func TestTermsOr(t *testing.T) {
	t.Parallel()
	require.Equal(t, 30, customeraccount.TermsOr(nil, 30))
	require.Equal(t, 0, customeraccount.TermsOr(ptr(0), 30), "zero days is the customer's own terms")
	require.Equal(t, 60, customeraccount.TermsOr(ptr(60), 30))
}

func TestState(t *testing.T) {
	t.Parallel()
	acc := newAccount(t)
	in := customeraccount.GateInput{Enabled: true, Enforcement: "block", DefaultLimitPaise: 100, BlockOnOverdue: true, Account: acc, ExposurePaise: 50}
	require.Equal(t, customeraccount.StateOK, customeraccount.StateOf(in))
	in.ExposurePaise = 101
	require.Equal(t, customeraccount.StateOverLimit, customeraccount.StateOf(in))
	in.OverduePaise = 1
	require.Equal(t, customeraccount.StateOverdue, customeraccount.StateOf(in), "overdue ranks above over limit")
	require.NoError(t, acc.Change(customeraccount.ChangeInput{Hold: customeraccount.HoldOn, Reason: "x", By: "m", Now: day("2026-11-30")}))
	require.Equal(t, customeraccount.StateOnHold, customeraccount.StateOf(in))
}

func TestOverdueCutoff_IsTheBusinessDayLessTheGrace(t *testing.T) {
	t.Parallel()
	// 2026-06-02 20:00 UTC is already 2026-06-03 at +14h; 3 grace days give 2026-05-31.
	now := time.Date(2026, 6, 2, 20, 0, 0, 0, time.UTC)
	got := customeraccount.OverdueCutoff(now, 14*60, 3)
	if got.Format("2006-01-02") != "2026-05-31" {
		t.Fatalf("cutoff = %s, want 2026-05-31", got.Format("2006-01-02"))
	}
	if got := customeraccount.OverdueCutoff(now, 0, 0); got.Format("2006-01-02") != "2026-06-02" {
		t.Fatalf("no grace cutoff = %s, want 2026-06-02", got.Format("2006-01-02"))
	}
}

const (
	importTenant = "6a1f0c2e-1111-4c1d-9e0a-000000000001"
	importLead   = "6a1f0c2e-2222-4c1d-9e0a-000000000002"
	importMember = "6a1f0c2e-3333-4c1d-9e0a-000000000003"
)

func TestNewImported_IsVersionOneWithItsImportChange(t *testing.T) {
	t.Parallel()
	now := day("2026-12-10")
	a, err := customeraccount.NewImported(importTenant, importLead, ptr(30), ptr(int64(5000000)), importOrigin(t), importMember, uuid.Nil, now)
	require.NoError(t, err)
	require.Equal(t, 30, *a.TermsDays())
	require.Equal(t, int64(5000000), *a.LimitPaise())
	require.Equal(t, customeraccount.HoldAuto, a.Hold())
	require.EqualValues(t, 1, a.Version())
	require.EqualValues(t, importMember, a.UpdatedBy())
	require.Equal(t, now, a.UpdatedAt())
	require.Equal(t, []customeraccount.Change{{
		Version: 1, TermsDays: ptr(30), LimitPaise: ptr(int64(5000000)), Hold: customeraccount.HoldAuto, PriceTier: "ptr",
		Reason: customeraccount.ImportedReason, By: importMember, At: now,
	}}, a.PullChanges())
}

func TestNewImported_ByAnOperatorRecordsThePerson(t *testing.T) {
	t.Parallel()
	op := uuid.New()
	a, err := customeraccount.NewImported(importTenant, importLead, ptr(0), nil, importOrigin(t), "", op, day("2026-12-10"))
	require.NoError(t, err)
	require.Empty(t, a.UpdatedBy())
	ch := a.PullChanges()
	require.Len(t, ch, 1)
	require.Equal(t, op, ch[0].Operator)
	require.Empty(t, ch[0].By)
}

func TestNewImported_Refusals(t *testing.T) {
	t.Parallel()
	now := day("2026-12-10")
	for name, tc := range map[string]struct {
		tenant, lead string
		terms        *int
		limit        *int64
		member       string
		op           uuid.UUID
		at           time.Time
		want         error
	}{
		"no tenant":          {"", importLead, ptr(30), nil, importMember, uuid.Nil, now, customeraccount.ErrInvalid},
		"no lead":            {importTenant, "", ptr(30), nil, importMember, uuid.Nil, now, customeraccount.ErrInvalid},
		"terms out of range": {importTenant, importLead, ptr(366), nil, importMember, uuid.Nil, now, customeraccount.ErrInvalid},
		"negative terms":     {importTenant, importLead, ptr(-1), nil, importMember, uuid.Nil, now, customeraccount.ErrInvalid},
		"negative limit":     {importTenant, importLead, nil, ptr(int64(-1)), importMember, uuid.Nil, now, customeraccount.ErrInvalid},
		"no author":          {importTenant, importLead, ptr(30), nil, "", uuid.Nil, now, completeness.ErrAuthor},
		"two authors":        {importTenant, importLead, ptr(30), nil, importMember, uuid.New(), now, completeness.ErrAuthor},
		"no clock":           {importTenant, importLead, ptr(30), nil, importMember, uuid.Nil, time.Time{}, customeraccount.ErrInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := customeraccount.NewImported(tenancy.ID(tc.tenant), tc.lead, tc.terms, tc.limit, importOrigin(t), memberid.ID(tc.member), tc.op, tc.at)
			require.ErrorIs(t, err, tc.want)
		})
	}
}

func importOrigin(t *testing.T) bulkimport.Origin {
	t.Helper()
	o, err := bulkimport.NewOrigin(uuid.MustParse("6a1f0c2e-4444-4c1d-9e0a-000000000004"), "CUST-1")
	require.NoError(t, err)
	return o
}

// An imported account is NewAccount plus one Change: the same account a person's first Change makes,
// plus its provenance, and the import's one history row.
func TestNewImported_IsNewAccountPlusChange(t *testing.T) {
	t.Parallel()
	now := day("2026-12-10")
	imported, err := customeraccount.NewImported(importTenant, importLead, ptr(30), ptr(int64(5000000)), importOrigin(t), importMember, uuid.Nil, now)
	require.NoError(t, err)

	byHand, err := customeraccount.NewAccount(importTenant, importLead)
	require.NoError(t, err)
	require.NoError(t, byHand.Change(customeraccount.ChangeInput{TermsDays: ptr(30), LimitPaise: ptr(int64(5000000)),
		Hold: customeraccount.HoldAuto, Reason: customeraccount.ImportedReason, By: importMember, Now: now}))

	require.Equal(t, byHand.Version(), imported.Version())
	require.Equal(t, byHand.TermsDays(), imported.TermsDays())
	require.Equal(t, byHand.LimitPaise(), imported.LimitPaise())
	require.Equal(t, byHand.PullChanges(), imported.PullChanges())
	require.Equal(t, importOrigin(t), imported.Origin())
}

// Both factories record Registered, with the source that tells the paths apart.
func TestFactories_RecordRegistered(t *testing.T) {
	t.Parallel()
	byHand, err := customeraccount.NewAccount(importTenant, importLead)
	require.NoError(t, err)
	require.Equal(t, []customeraccount.Registered{{TenantID: importTenant, LeadID: importLead, Source: customeraccount.SourceManual}}, byHand.PullEvents())
	require.Empty(t, byHand.PullEvents(), "pulled once")

	imported, err := customeraccount.NewImported(importTenant, importLead, ptr(30), nil, importOrigin(t), importMember, uuid.Nil, day("2026-12-10"))
	require.NoError(t, err)
	require.Equal(t, []customeraccount.Registered{{TenantID: importTenant, LeadID: importLead, Source: customeraccount.SourceImport, Origin: importOrigin(t)}}, imported.PullEvents())
}

func TestAccount_PriceTier(t *testing.T) {
	t.Parallel()
	a, err := customeraccount.NewAccount("tenant", "lead")
	if err != nil {
		t.Fatal(err)
	}
	change := func(tier string) error {
		return a.Change(customeraccount.ChangeInput{Hold: customeraccount.HoldAuto, PriceTier: tier, Reason: "r", By: "m", Now: time.Unix(1, 0)})
	}
	if a.PriceTier() != "ptr" {
		t.Fatalf("default tier %q", a.PriceTier())
	}
	if err := change("pts"); err != nil || a.PriceTier() != "pts" {
		t.Fatalf("set pts: %v %q", err, a.PriceTier())
	}
	if err := change(""); err != nil || a.PriceTier() != "pts" {
		t.Fatalf("empty keeps: %v %q", err, a.PriceTier())
	}
	if err := change("mrp"); err == nil {
		t.Fatal("unknown tier accepted")
	}
}
