package approval_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
)

var at = time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)

func rank(v int) *int { return &v }

func discount(t *testing.T) *approval.Request {
	t.Helper()
	r, err := approval.New(approval.NewInput{
		ID: "a-1", TenantID: "t-1", Kind: approval.KindDiscount,
		Subject:        approval.Subject{QuotationID: "q-1", RevisionNumber: 2, Ref: "QT-0935", CustomerLeadID: "lead-1"},
		RequestedValue: 800, LimitAtRequest: 500, Requester: "rep", RequesterRank: 50,
		Reason: "matching the distributor's rate", Now: at,
	})
	require.NoError(t, err)
	return r
}

func boss() approval.Decider {
	return approval.Decider{MembershipID: "boss", Rank: rank(30), Above: true, Permitted: true, LimitCovers: true}
}

func TestMayView(t *testing.T) {
	t.Parallel()
	r := discount(t)
	require.True(t, r.MayView(approval.Decider{MembershipID: "rep"}), "the requester")
	require.True(t, r.MayView(boss()), "an approver above")
	require.False(t, r.MayView(approval.Decider{MembershipID: "peer", Permitted: true}), "an approver elsewhere in the tree")
	require.False(t, r.MayView(approval.Decider{MembershipID: "boss", Above: true}), "a manager above without the permission")
}

func TestNew_RefusesWhatTheRequesterMayDoThemselves(t *testing.T) {
	t.Parallel()
	_, err := approval.New(approval.NewInput{
		ID: "a-1", TenantID: "t-1", Kind: approval.KindDiscount,
		Subject:        approval.Subject{QuotationID: "q-1", RevisionNumber: 1, Ref: "QT-0001", CustomerLeadID: "lead-1"},
		RequestedValue: 500, LimitAtRequest: 500, Requester: "rep", RequesterRank: 50,
		Reason: "matching the distributor's rate", Now: at,
	})
	require.ErrorIs(t, err, approval.ErrWithinLimit)

	// A 0% revision is within any limit: within_limit, not invalid (APR-M3).
	_, err = approval.New(approval.NewInput{
		ID: "a-1", TenantID: "t-1", Kind: approval.KindDiscount,
		Subject:        approval.Subject{QuotationID: "q-1", RevisionNumber: 1, Ref: "QT-0001", CustomerLeadID: "lead-1"},
		RequestedValue: 0, LimitAtRequest: 500, Requester: "rep", RequesterRank: 50,
		Reason: "matching the distributor's rate", Now: at,
	})
	require.ErrorIs(t, err, approval.ErrWithinLimit)
}

func TestNew_ReasonAndSubjectAreRequired(t *testing.T) {
	t.Parallel()
	base := approval.NewInput{
		ID: "a-1", TenantID: "t-1", Kind: approval.KindWriteOff,
		Subject:        approval.Subject{OrderID: "o-1", InvoiceID: "i-1", Ref: "SO-0001", CustomerLeadID: "lead-1"},
		RequestedValue: 90000, LimitAtRequest: 0, Requester: "acc", RequesterRank: 50,
		Reason: "short payment on delivery", Now: at,
	}
	short := base
	short.Reason = "too short"
	_, err := approval.New(short)
	require.ErrorIs(t, err, approval.ErrInvalid)

	mixed := base
	mixed.Subject.QuotationID = "q-1"
	_, err = approval.New(mixed)
	require.ErrorIs(t, err, approval.ErrInvalid)

	r, err := approval.New(base)
	require.NoError(t, err)
	require.Equal(t, approval.StatePending, r.State())
	require.Len(t, r.PullEvents(), 1)
}

// TestMayDecide is the decide rule (ADR 0076 W10, extended).
func TestMayDecide(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		edit func(d *approval.Decider)
		want error
	}{
		{name: "an eligible senior above the requester", edit: func(*approval.Decider) {}},
		{name: "the requester themselves", edit: func(d *approval.Decider) { d.MembershipID = "rep"; d.Rank = rank(10) }, want: approval.ErrSelfDecision},
		{name: "a member not above the requester", edit: func(d *approval.Decider) { d.Above = false }, want: approval.ErrNotAbove},
		{name: "a member without the approving permission", edit: func(d *approval.Decider) { d.Permitted = false }, want: approval.ErrNotPermitted},
		{name: "a peer of the same rank", edit: func(d *approval.Decider) { d.Rank = rank(50) }, want: approval.ErrNotSenior},
		{name: "no rank claim", edit: func(d *approval.Decider) { d.Rank = nil }, want: approval.ErrNotSenior},
		{name: "a limit that does not cover the value", edit: func(d *approval.Decider) { d.LimitCovers = false }, want: approval.ErrOverDeciderLimit},
		{name: "an impersonation session", edit: func(d *approval.Decider) { d.Impersonating = true }, want: approval.ErrImpersonation},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := boss()
			tc.edit(&d)
			err := discount(t).MayDecide(d)
			if tc.want == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tc.want)
		})
	}
}

func TestDecisions(t *testing.T) {
	t.Parallel()
	t.Run("approve once", func(t *testing.T) {
		t.Parallel()
		r := discount(t)
		require.NoError(t, r.Approve(boss(), "", at.Add(time.Hour)))
		require.Equal(t, approval.StateApproved, r.State())
		require.Equal(t, membership.ID("boss"), *r.DecidedBy())
		require.ErrorIs(t, r.Approve(boss(), "", at), approval.ErrInvalidTransition)
		require.ErrorIs(t, r.Withdraw("rep", at), approval.ErrInvalidTransition)
	})
	t.Run("a discount approval posts no write-off", func(t *testing.T) {
		t.Parallel()
		require.ErrorIs(t, discount(t).Approve(boss(), "wo-1", at), approval.ErrInvalid)
	})
	t.Run("reject needs a reason", func(t *testing.T) {
		t.Parallel()
		r := discount(t)
		require.ErrorIs(t, r.Reject(boss(), "  ", at), approval.ErrInvalid)
		require.NoError(t, r.Reject(boss(), "margin too thin", at))
		require.Equal(t, "margin too thin", r.DecisionReason())
	})
	t.Run("only the requester withdraws", func(t *testing.T) {
		t.Parallel()
		r := discount(t)
		require.ErrorIs(t, r.Withdraw("boss", at), approval.ErrNotRequester)
		require.NoError(t, r.Withdraw("rep", at))
		require.Equal(t, approval.StateWithdrawn, r.State())
	})
	t.Run("a revision supersedes pending and approved, nothing else", func(t *testing.T) {
		t.Parallel()
		pending := discount(t)
		require.True(t, pending.Supersede(at))
		require.Equal(t, approval.StateSuperseded, pending.State())

		approved := discount(t)
		require.NoError(t, approved.Approve(boss(), "", at))
		require.True(t, approved.Supersede(at))

		rejected := discount(t)
		require.NoError(t, rejected.Reject(boss(), "no", at))
		require.False(t, rejected.Supersede(at))
		require.Equal(t, approval.StateRejected, rejected.State())
	})
}
