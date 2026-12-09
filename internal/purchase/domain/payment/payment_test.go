package payment_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
)

var now = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

func input(amount int64, allocs ...payment.Allocation) payment.NewInput {
	return payment.NewInput{ID: payment.ID(ids.NewV7().String()), TenantID: tenant.ID(ids.NewV7().String()), NumberSeq: 1,
		Actor: membership.ID(ids.NewV7().String()), SupplierID: ids.NewV7().String(), AmountPaise: amount,
		Method: payment.MethodNEFT, Reference: "UTR1", PaidOn: now, Allocations: allocs, Now: now}
}

func alloc(amount int64) payment.Allocation {
	return payment.Allocation{BillID: ids.NewV7().String(), AmountPaise: amount}
}

func TestNew_RestIsOnAccount(t *testing.T) {
	t.Parallel()
	p, err := payment.New(input(100000, alloc(60000), alloc(30000)))
	require.NoError(t, err)
	require.EqualValues(t, 10000, p.OnAccountPaise(), "what is not set against a bill is an advance")
	require.Len(t, p.Allocations(), 2)
	require.Len(t, p.PullEvents(), 1)

	all, err := payment.New(input(100000, alloc(100000)))
	require.NoError(t, err)
	require.Zero(t, all.OnAccountPaise())

	advance, err := payment.New(input(5000))
	require.NoError(t, err)
	require.EqualValues(t, 5000, advance.OnAccountPaise())
}

func TestNew_Refusals(t *testing.T) {
	t.Parallel()
	_, err := payment.New(input(100000, alloc(60000), alloc(40001)))
	require.ErrorIs(t, err, payment.ErrInvalid, "allocations above the payment")
	_, err = payment.New(input(0))
	require.ErrorIs(t, err, payment.ErrInvalid)
	_, err = payment.New(input(100, alloc(0)))
	require.ErrorIs(t, err, payment.ErrInvalid, "an allocation of nothing")
	a := alloc(10)
	_, err = payment.New(input(100, a, a))
	require.ErrorIs(t, err, payment.ErrInvalid, "one bill twice")
	in := input(100)
	in.Method = "barter"
	_, err = payment.New(in)
	require.ErrorIs(t, err, payment.ErrInvalid)
}

// PUR-I23: money held on account is set against later bills, never more than is held; a bill already
// allocated takes more on the same allocation.
func TestApplyAdvance(t *testing.T) {
	t.Parallel()
	first := alloc(20000)
	p, err := payment.New(input(100000, first))
	require.NoError(t, err)
	p.PullEvents()
	require.ErrorIs(t, p.ApplyAdvance([]payment.Allocation{alloc(80001)}, now), payment.ErrExceedsOnAccount)
	require.ErrorIs(t, p.ApplyAdvance(nil, now), payment.ErrInvalid)
	later := alloc(50000)
	require.NoError(t, p.ApplyAdvance([]payment.Allocation{later, {BillID: first.BillID, AmountPaise: 10000}}, now))
	require.EqualValues(t, 20000, p.OnAccountPaise())
	require.Equal(t, []payment.Allocation{{BillID: first.BillID, AmountPaise: 30000}, later}, p.Allocations())
	require.EqualValues(t, 1, p.Version())
	ev := p.PullEvents()
	require.Len(t, ev, 1)
	require.Equal(t, payment.ActionAdvanceApplied, ev[0].(payment.ChangedEvent).Action)
}

// An allocation names a bill or an opening payable (what was owed at the cut-over), exactly one; the
// same opening twice is refused like the same bill twice, and a bill and an opening of the same id are
// different targets. Money on account is set against an opening too, adding to its allocation.
func TestAllocation_ToAnOpeningPayable(t *testing.T) {
	t.Parallel()
	opening := payment.Allocation{OpeningPayableID: ids.NewV7().String(), AmountPaise: 40000}
	p, err := payment.New(input(100000, alloc(50000), opening))
	require.NoError(t, err)
	require.EqualValues(t, 10000, p.OnAccountPaise())

	for name, a := range map[string]payment.Allocation{
		"neither":         {AmountPaise: 10},
		"both":            {BillID: ids.NewV7().String(), OpeningPayableID: ids.NewV7().String(), AmountPaise: 10},
		"not a uuid":      {OpeningPayableID: "op-1", AmountPaise: 10},
		"nothing applied": {OpeningPayableID: ids.NewV7().String()},
	} {
		_, err := payment.New(input(100, a))
		require.ErrorIs(t, err, payment.ErrInvalid, name)
	}
	_, err = payment.New(input(100, payment.Allocation{OpeningPayableID: opening.OpeningPayableID, AmountPaise: 10},
		payment.Allocation{OpeningPayableID: opening.OpeningPayableID, AmountPaise: 10}))
	require.ErrorIs(t, err, payment.ErrInvalid, "one opening twice")
	same := ids.NewV7().String()
	_, err = payment.New(input(100, payment.Allocation{BillID: same, AmountPaise: 10}, payment.Allocation{OpeningPayableID: same, AmountPaise: 10}))
	require.NoError(t, err, "a bill and an opening are different targets")

	require.NoError(t, p.ApplyAdvance([]payment.Allocation{{OpeningPayableID: opening.OpeningPayableID, AmountPaise: 5000}}, now))
	require.EqualValues(t, 5000, p.OnAccountPaise())
	require.Equal(t, payment.Allocation{OpeningPayableID: opening.OpeningPayableID, AmountPaise: 45000}, p.Allocations()[1])
}

// The stored JSON keeps a bill allocation as it always was and names an opening by its own key.
func TestAllocation_JSON(t *testing.T) {
	t.Parallel()
	got, err := json.Marshal([]payment.Allocation{{BillID: "b", AmountPaise: 1}, {OpeningPayableID: "o", AmountPaise: 2}})
	require.NoError(t, err)
	require.JSONEq(t, `[{"bill_id":"b","amount_paise":1},{"opening_payable_id":"o","amount_paise":2}]`, string(got))
}
