package customeraccount_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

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
		Account: acc, ExposurePaise: 40000, OrderTotalPaise: 50000, Today: day("2026-11-30"),
	}
	if mut != nil {
		mut(&in)
	}
	return customeraccount.Evaluate(in)
}

func TestEvaluate(t *testing.T) {
	t.Parallel()
	acc := newAccount(t)
	overdue := day("2026-11-01")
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
		{"overdue past grace", func(in *customeraccount.GateInput) { in.OldestDueOn = &overdue }, []customeraccount.Reason{customeraccount.ReasonOverdue}, true, false},
		{"overdue inside grace", func(in *customeraccount.GateInput) { in.OldestDueOn = &overdue; in.OverdueGraceDays = 30 }, nil, false, false},
		{"overdue ignored when the rule is off", func(in *customeraccount.GateInput) { in.OldestDueOn = &overdue; in.BlockOnOverdue = false }, nil, false, false},
		{"both reasons", func(in *customeraccount.GateInput) { in.ExposurePaise = 60000; in.OldestDueOn = &overdue }, []customeraccount.Reason{customeraccount.ReasonOverLimit, customeraccount.ReasonOverdue}, true, false},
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
	overdue := day("2026-11-01")
	in := customeraccount.GateInput{Enabled: true, Enforcement: "block", DefaultLimitPaise: 100, BlockOnOverdue: true, Account: acc, ExposurePaise: 50, Today: day("2026-11-30")}
	require.Equal(t, customeraccount.StateOK, customeraccount.StateOf(in))
	in.ExposurePaise = 101
	require.Equal(t, customeraccount.StateOverLimit, customeraccount.StateOf(in))
	in.OldestDueOn = &overdue
	require.Equal(t, customeraccount.StateOverdue, customeraccount.StateOf(in), "overdue ranks above over limit")
	require.NoError(t, acc.Change(customeraccount.ChangeInput{Hold: customeraccount.HoldOn, Reason: "x", By: "m", Now: day("2026-11-30")}))
	require.Equal(t, customeraccount.StateOnHold, customeraccount.StateOf(in))
}
