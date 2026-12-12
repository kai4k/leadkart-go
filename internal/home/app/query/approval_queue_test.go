package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/home/app/query"
)

type permissionQueue struct{ res query.PermissionRequests }

func (p permissionQueue) OldestDecidable(context.Context, tenancy.ID, int) (query.PermissionRequests, error) {
	return p.res, nil
}

type orderQueue struct{ res query.OrderApprovals }

func (o orderQueue) OldestDecidable(context.Context, tenancy.ID, query.Caller, int, int) (query.OrderApprovals, error) {
	return o.res, nil
}

type emailQueue struct{ res query.EmailChangeRequests }

func (e emailQueue) Decidable(context.Context, tenancy.ID, int) (query.EmailChangeRequests, error) {
	return e.res, nil
}

type namesOf map[string]string

func (n namesOf) MemberNames(_ context.Context, _ tenancy.ID, ids []string) (map[string]homefacts.MemberName, error) {
	out := map[string]homefacts.MemberName{}
	for _, id := range ids {
		out[id] = homefacts.MemberName{Name: n[id]}
	}
	return out, nil
}

var queueAt = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

func minutesAgo(m int) time.Time { return queueAt.Add(-time.Duration(m) * time.Minute) }

// a caller who decides in every queue
func decider() query.Caller {
	rank := 1
	return query.Caller{
		MembershipID: "me", Rank: &rank, DecidesPermissions: true, DecidesEmailChanges: true, MayApproveDiscount: true, MayApproveWriteOff: true,
	}
}

func TestApprovalQueue_CountIsTheSumAndCappedIsTheOr(t *testing.T) {
	t.Parallel()
	h := query.NewApprovalQueueHandler(
		permissionQueue{query.PermissionRequests{Count: 3, Capped: false}},
		orderQueue{query.OrderApprovals{Count: 100, Capped: true}},
		emailQueue{query.EmailChangeRequests{Rows: []query.PendingRow{{ID: "e1", RequesterMembershipID: "r1", CreatedAt: minutesAgo(1)}, {ID: "e2", RequesterMembershipID: "r1", CreatedAt: minutesAgo(2)}}}},
		namesOf{})

	got, err := h.For(decider()).Decidable(t.Context(), "t1", 5)
	require.NoError(t, err)
	require.EqualValues(t, 3+100+2, got.Count)
	require.True(t, got.CountCapped, "one capped queue makes the sum a floor")

	exact := query.NewApprovalQueueHandler(permissionQueue{query.PermissionRequests{Count: 3}}, orderQueue{}, emailQueue{}, namesOf{})
	got, err = exact.For(decider()).Decidable(t.Context(), "t1", 5)
	require.NoError(t, err)
	require.EqualValues(t, 3, got.Count)
	require.False(t, got.CountCapped)
}

func TestApprovalQueue_RowsAreTheOldestAcrossKinds(t *testing.T) {
	t.Parallel()
	h := query.NewApprovalQueueHandler(
		permissionQueue{query.PermissionRequests{Count: 2, Oldest: []query.PendingRow{
			{ID: "p1", RequesterMembershipID: "m-p1", CreatedAt: minutesAgo(50)}, {ID: "p2", RequesterMembershipID: "m-p2", CreatedAt: minutesAgo(5)}}}},
		orderQueue{query.OrderApprovals{Count: 1, Oldest: []homefacts.PendingRequest{{ID: "o1", Kind: homefacts.ApprovalKindWriteOff, CreatedAt: minutesAgo(30), RequesterName: "Asha"}},
			PerKind: []homefacts.KindApprovals{{Count: 1, Oldest: homefacts.PendingRequest{ID: "o1", Kind: homefacts.ApprovalKindWriteOff}}}}},
		emailQueue{query.EmailChangeRequests{Rows: []query.PendingRow{{ID: "e1", RequesterMembershipID: "m-e1", CreatedAt: minutesAgo(40)}}}},
		namesOf{"m-p1": "Ravi", "m-p2": "Sunil", "m-e1": "Meera"})

	got, err := h.For(decider()).Decidable(t.Context(), "t1", 3)
	require.NoError(t, err)
	var ids, names []string
	for _, r := range got.Oldest {
		ids, names = append(ids, r.ID), append(names, r.RequesterName)
	}
	require.Equal(t, []string{"p1", "e1", "o1"}, ids, "the oldest first across the three queues, cut to the rows asked")
	require.Equal(t, []string{"Ravi", "Meera", "Asha"}, names, "Identity's requesters are named in one call, Orders' arrive named")
	require.Equal(t, "Ravi", got.ByKind[""].Oldest.RequesterName)
	require.Contains(t, got.ByKind, homefacts.ApprovalKindEmailChange)
	require.Contains(t, got.ByKind, homefacts.ApprovalKindWriteOff)

	cut, err := h.For(decider()).Decidable(t.Context(), "t1", 1)
	require.NoError(t, err)
	require.Len(t, cut.Oldest, 1)
	require.Equal(t, "p1", cut.Oldest[0].ID)
}

func TestApprovalQueue_NoQueueWhenTheCallerDecidesNothing(t *testing.T) {
	t.Parallel()
	h := query.NewApprovalQueueHandler(
		permissionQueue{query.PermissionRequests{Count: 9}},
		orderQueue{query.OrderApprovals{Count: 9}},
		emailQueue{query.EmailChangeRequests{Rows: []query.PendingRow{{ID: "e1"}}}},
		namesOf{})

	require.False(t, h.For(query.Caller{MembershipID: "me"}).Decides())
	got, err := h.For(query.Caller{MembershipID: "me"}).Decidable(t.Context(), "t1", 5)
	require.NoError(t, err)
	require.Zero(t, got.Count, "a queue the caller may not decide in is never read")

	rank := 1
	impersonating := query.Caller{MembershipID: "me", Rank: &rank, Impersonating: true, MayApproveDiscount: true}
	require.False(t, h.For(impersonating).Decides(), "an impersonation session decides no order request")
	require.True(t, h.For(decider()).Decides())
	require.False(t, query.ApprovalQueueHandler{}.For(decider()).Decides(), "no queue wired: nothing to decide in")

	require.Panics(t, func() { query.NewApprovalQueueHandler(nil, nil, nil, nil) })
	require.Panics(t, func() { query.NewApprovalQueueHandler(permissionQueue{}, orderQueue{}, nil, namesOf{}) }, "a queue left nil would silently under-count")
}
