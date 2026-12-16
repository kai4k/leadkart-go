package payment_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
)

var now = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

// input is a payment of amount of which applied was set against bills and openings at entry.
func input(amount, applied int64) payment.NewInput {
	return payment.NewInput{ID: payment.ID(ids.NewV7().String()), TenantID: tenant.ID(ids.NewV7().String()), NumberSeq: 1,
		Actor: membership.ID(ids.NewV7().String()), SupplierID: ids.NewV7().String(), AmountPaise: amount,
		Method: payment.MethodNEFT, Reference: "UTR1", PaidOn: now, AppliedPaise: applied, Now: now}
}

func TestPayment_NewKeepsTheRestOnAccount(t *testing.T) {
	t.Parallel()
	p, err := payment.New(input(10000, 6000))
	require.NoError(t, err)
	require.EqualValues(t, 4000, p.OnAccountPaise(), "what is not set against a bill is an advance")
	require.Len(t, p.PullEvents(), 1)

	all, err := payment.New(input(10000, 10000))
	require.NoError(t, err)
	require.Zero(t, all.OnAccountPaise())

	advance, err := payment.New(input(5000, 0))
	require.NoError(t, err)
	require.EqualValues(t, 5000, advance.OnAccountPaise())

	_, err = payment.New(input(10000, 10001))
	require.ErrorIs(t, err, payment.ErrInvalid, "applied above the payment")
	_, err = payment.New(input(10000, -1))
	require.ErrorIs(t, err, payment.ErrInvalid, "a negative applied amount")
}

func TestNew_Refusals(t *testing.T) {
	t.Parallel()
	_, err := payment.New(input(0, 0))
	require.ErrorIs(t, err, payment.ErrInvalid)
	in := input(100, 0)
	in.Method = "barter"
	_, err = payment.New(in)
	require.ErrorIs(t, err, payment.ErrInvalid)
}

func TestPayment_UseAndRestoreCredit(t *testing.T) {
	t.Parallel()
	p, err := payment.New(input(10000, 6000))
	require.NoError(t, err)
	p.PullEvents()
	v := p.Version()

	require.ErrorIs(t, p.UseCredit(4001, now), creditapplication.ErrExceedsCredit)
	require.ErrorIs(t, p.UseCredit(0, now), payment.ErrInvalid)
	require.EqualValues(t, 4000, p.OnAccountPaise(), "a refusal moves nothing")
	require.Equal(t, v, p.Version())

	require.NoError(t, p.UseCredit(4000, now))
	require.Zero(t, p.OnAccountPaise())
	require.Equal(t, v+1, p.Version())
	require.NoError(t, p.RestoreCredit(4000, now))
	require.EqualValues(t, 4000, p.OnAccountPaise())
	require.ErrorIs(t, p.RestoreCredit(6001, now), payment.ErrInvalid, "never more on account than was paid")
	require.ErrorIs(t, p.RestoreCredit(0, now), payment.ErrInvalid)
	require.NoError(t, p.RestoreCredit(6000, now), "an application at entry comes back too")
	require.EqualValues(t, 10000, p.OnAccountPaise())
	require.ErrorIs(t, p.RestoreCredit(1, now), payment.ErrInvalid)
	require.Empty(t, p.PullEvents(), "the application records the fact")
}

func TestPayment_Cancel(t *testing.T) {
	t.Parallel()
	p, err := payment.New(input(10000, 6000))
	require.NoError(t, err)
	p.PullEvents()
	by := creditapplication.Author{MembershipID: membership.ID(ids.NewV7().String())}
	later := now.Add(time.Hour)

	require.ErrorIs(t, p.Cancel("entered twice", by, later), payment.ErrInvalid, "reverse its applications first")
	require.Nil(t, p.CancelledAt())

	require.NoError(t, p.RestoreCredit(6000, later))
	require.ErrorIs(t, p.Cancel(" ", by, later), payment.ErrInvalid, "a reason is required")
	require.ErrorIs(t, p.Cancel("entered twice", creditapplication.Author{}, later), payment.ErrInvalid, "someone cancels")
	require.ErrorIs(t, p.Cancel("entered twice", creditapplication.Author{MembershipID: by.MembershipID, OperatorPersonID: ids.NewV7().String()}, later),
		payment.ErrInvalid, "a member or the operator person, never both")
	require.ErrorIs(t, p.Cancel("entered twice", creditapplication.Author{OperatorPersonID: "op-1"}, later), payment.ErrInvalid, "a uuid")
	v := p.Version()
	require.NoError(t, p.Cancel("  entered twice ", by, later))
	require.NotNil(t, p.CancelledAt())
	require.Equal(t, later, *p.CancelledAt())
	require.Equal(t, "entered twice", p.CancelReason())
	require.Equal(t, by, p.CancelledBy())
	require.Equal(t, v+1, p.Version())
	require.EqualValues(t, 10000, p.OnAccountPaise(), "the number stays; its money is no longer counted")
	evs := p.PullEvents()
	require.Len(t, evs, 1)
	require.Equal(t, payment.Cancelled{PaymentID: p.ID(), TenantID: p.TenantID(), SupplierID: p.SupplierID(), AmountPaise: 10000,
		Reason: "entered twice", At: later}, evs[0])

	require.ErrorIs(t, p.Cancel("again", by, later), payment.ErrAlreadyCancelled)
	require.ErrorIs(t, p.UseCredit(1, later), creditapplication.ErrSourceNotCredit, "a cancelled payment is no source")

	at := *p.CancelledAt()
	cancelled := payment.UnmarshalFromDB(payment.Snapshot{ID: p.ID(), TenantID: p.TenantID(), NumberSeq: 1, SupplierID: p.SupplierID(),
		AmountPaise: 10000, Method: payment.MethodNEFT, PaidOn: now, OnAccount: 10000, CancelledAt: &at, CancelReason: "entered twice",
		CancelledBy: by})
	require.Equal(t, later, *cancelled.CancelledAt())
	require.Equal(t, "entered twice", cancelled.CancelReason())
	require.Equal(t, by, cancelled.CancelledBy())
	require.ErrorIs(t, cancelled.Cancel("again", by, later), payment.ErrAlreadyCancelled)
}

// LeadKart staff working inside the company's operator scope cancel as the operator person (ADR 0080), and the
// payment says so after a round trip.
func TestPayment_CancelByOperatorPerson(t *testing.T) {
	t.Parallel()
	p, err := payment.New(input(10000, 0))
	require.NoError(t, err)
	operator := creditapplication.Author{OperatorPersonID: ids.NewV7().String()}

	require.NoError(t, p.Cancel("wrong supplier", operator, now))
	require.Equal(t, operator, p.CancelledBy())

	at := *p.CancelledAt()
	read := payment.UnmarshalFromDB(payment.Snapshot{ID: p.ID(), TenantID: p.TenantID(), NumberSeq: 1, SupplierID: p.SupplierID(),
		AmountPaise: 10000, Method: payment.MethodNEFT, PaidOn: now, OnAccount: 10000, CancelledAt: &at, CancelReason: "wrong supplier",
		CancelledBy: operator})
	require.Equal(t, operator, read.CancelledBy())
}

// CheckNew is New's refusal, decided before the number is taken: it needs none and builds nothing.
func TestCheckNew_IsNewsRefusalWithoutANumber(t *testing.T) {
	t.Parallel()
	in := input(10000, 6000)
	in.NumberSeq = 0
	require.NoError(t, payment.CheckNew(in))
	in.AppliedPaise = 10001
	require.ErrorIs(t, payment.CheckNew(in), payment.ErrInvalid, "applications above the amount")
	in = input(0, 0)
	in.NumberSeq = 0
	require.ErrorIs(t, payment.CheckNew(in), payment.ErrInvalid)
}
