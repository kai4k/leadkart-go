package cancelsettlement_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cancelsettlement"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

func settled(money cancelsettlement.Money, kept, refunded int64) cancelsettlement.NewInput {
	return cancelsettlement.NewInput{TenantID: tenant.ID(uuid.NewString()), OrderID: cancelsettlement.ID(uuid.NewString()), Money: money,
		KeptPaise: kept, RefundedPaise: refunded, Author: creditapplication.Author{MembershipID: membership.ID(uuid.NewString())},
		At: time.Date(2026, 12, 16, 10, 0, 0, 123456789, time.UTC)}
}

// The row's CHECKs, in Go: the choice decides which amount may be above zero, a settled row gives no reason, a failed
// one names one of the closed set and moves nothing, and the author is exactly one of the member and the operator person.
func TestNew_KeepsTheRowsRules(t *testing.T) {
	t.Parallel()
	failed := func(reason cancelsettlement.FailureReason) cancelsettlement.NewInput {
		in := settled(cancelsettlement.MoneyRefund, 0, 0)
		in.Outcome, in.FailureReason = cancelsettlement.Failed, reason
		return in
	}
	operator := settled(cancelsettlement.MoneyNone, 0, 0)
	operator.Author = creditapplication.Author{OperatorPersonID: uuid.NewString()}
	for name, tc := range map[string]struct {
		in cancelsettlement.NewInput
		ok bool
	}{
		"kept as an advance":              {settled(cancelsettlement.MoneyKeep, 30_000, 0), true},
		"refunded":                        {settled(cancelsettlement.MoneyRefund, 0, 30_000), true},
		"no money":                        {settled(cancelsettlement.MoneyNone, 0, 0), true},
		"by the operator person":          {operator, true},
		"failed before money":             {failed(cancelsettlement.ReasonRefundDatedBeforeMoney), true},
		"failed past the credit":          {failed(cancelsettlement.ReasonRefundExceedsCredit), true},
		"failed on a duplicate reference": {failed(cancelsettlement.ReasonRefundDuplicateReference), true},
		"keep refunds nothing":            {settled(cancelsettlement.MoneyKeep, 1, 1), false},
		"refund keeps nothing":            {settled(cancelsettlement.MoneyRefund, 1, 0), false},
		"none moves nothing":              {settled(cancelsettlement.MoneyNone, 0, 1), false},
		"a negative amount":               {settled(cancelsettlement.MoneyKeep, -1, 0), false},
		"a choice outside the set":        {settled("give_away", 0, 0), false},
		"failed without a reason":         {failed(""), false},
		"failed with a reason not in set": {failed("bank_down"), false},
		"settled with a reason": {func() cancelsettlement.NewInput {
			in := failed(cancelsettlement.ReasonRefundExceedsCredit)
			in.Outcome = cancelsettlement.Settled
			return in
		}(), false},
		"failed moving money": {func() cancelsettlement.NewInput {
			in := failed(cancelsettlement.ReasonRefundExceedsCredit)
			in.RefundedPaise = 5
			return in
		}(), false},
		"both authors": {func() cancelsettlement.NewInput {
			in := settled(cancelsettlement.MoneyNone, 0, 0)
			in.Author.OperatorPersonID = uuid.NewString()
			return in
		}(), false},
		"no author": {func() cancelsettlement.NewInput {
			in := settled(cancelsettlement.MoneyNone, 0, 0)
			in.Author = creditapplication.Author{}
			return in
		}(), false},
		"no order": {func() cancelsettlement.NewInput {
			in := settled(cancelsettlement.MoneyNone, 0, 0)
			in.OrderID = ""
			return in
		}(), false},
		"no time": {func() cancelsettlement.NewInput {
			in := settled(cancelsettlement.MoneyNone, 0, 0)
			in.At = time.Time{}
			return in
		}(), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, err := cancelsettlement.New(tc.in)
			if !tc.ok {
				require.ErrorIs(t, err, cancelsettlement.ErrInvalid)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.in.OrderID, s.OrderID())
			require.Equal(t, tc.in.Money, s.Money())
			require.Equal(t, tc.in.KeptPaise, s.KeptPaise())
			require.Equal(t, tc.in.RefundedPaise, s.RefundedPaise())
			require.Equal(t, tc.in.Author, s.Author())
			require.Equal(t, tc.in.At.Truncate(time.Microsecond), s.SettledAt(), "kept to the microsecond, as stored")
			want := cancelsettlement.Settled
			if tc.in.Outcome == cancelsettlement.Failed {
				want = cancelsettlement.Failed
			}
			require.Equal(t, want, s.Outcome(), "a settled outcome is the default")
			require.Equal(t, tc.in.FailureReason, s.FailureReason())
		})
	}
}

// The order's money choice names the settlement's: none when there was no money on it.
func TestMoneyOf(t *testing.T) {
	t.Parallel()
	require.Equal(t, cancelsettlement.MoneyNone, cancelsettlement.MoneyOf(""))
	require.Equal(t, cancelsettlement.MoneyKeep, cancelsettlement.MoneyOf(order.MoneyKeepAsAdvance))
	require.Equal(t, cancelsettlement.MoneyRefund, cancelsettlement.MoneyOf(order.MoneyRefund))
}
