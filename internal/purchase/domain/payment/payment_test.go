package payment_test

import (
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
