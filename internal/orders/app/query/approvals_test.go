package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval/approvaltest"
)

// subtreeOf answers a fixed reporting subtree whoever is asked about.
type subtreeOf []string

func (s subtreeOf) Subtree(context.Context, tenancy.ID, string) ([]hierarchy.Node, error) {
	out := make([]hierarchy.Node, 0, len(s))
	for _, id := range s {
		out = append(out, hierarchy.Node{ID: id})
	}
	return out, nil
}

type approvalsWorld struct {
	tid    tenant.ID
	repo   *approvaltest.FakeRepository
	reads  query.ApprovalReads
	caller approval.Caller
	limit  int64
}

// newApprovalsWorld seeds a manager (rank 20) whose team is rep-a, rep-b and the manager; the
// manager may approve discounts up to their rank's limit.
func newApprovalsWorld(t *testing.T) *approvalsWorld {
	t.Helper()
	rank := 20
	w := &approvalsWorld{
		tid:  tenant.ID("0197a2c0-0000-7000-8000-0000000000bb"),
		repo: approvaltest.NewFakeRepository(),
		caller: approval.Caller{
			MembershipID: "manager", Rank: &rank, MayApprove: func(approval.Kind) bool { return true },
		},
	}
	w.limit = int64(commercepolicy.Initial().Policy.DiscountLimitBps(&rank))
	var asked []int
	w.reads = query.NewApprovalReads(w.repo, subtreeOf{"manager", "rep-a", "rep-b"}, initialPolicy{}, countingNames{asked: &asked})
	return w
}

func (w *approvalsWorld) request(t *testing.T, id, requester string, rank int, bps int64) {
	t.Helper()
	r, err := approval.New(approval.NewInput{
		ID: approval.ID(id), TenantID: w.tid, Kind: approval.KindDiscount,
		Subject:        approval.Subject{QuotationID: "q-" + id, RevisionNumber: 1, Ref: "QT-0001", CustomerLeadID: "lead"},
		RequestedValue: bps, LimitAtRequest: 0,
		Requester: membership.ID(requester), RequesterRank: rank,
		Reason: "matching the distributor's rate", Now: time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC),
	})
	require.NoError(t, err)
	require.NoError(t, w.repo.Add(t.Context(), r))
}

func (w *approvalsWorld) box(t *testing.T, name string) []string {
	t.Helper()
	page, err := query.NewListApprovalsHandler(w.reads).Handle(t.Context(), query.ListApprovalsQuery{
		TenantID: w.tid, Caller: w.caller, Box: name, Kind: approval.KindDiscount, PageSize: 50,
	})
	require.NoError(t, err)
	ids := make([]string, 0, len(page.Items))
	for _, v := range page.Items {
		ids = append(ids, v.ID)
	}
	return ids
}

// A request above the caller's rank limit is not in their decide box, and neither is a request of
// someone outside their team or of equal rank.
func TestApprovals_ToDecideRespectsTheRankLimit(t *testing.T) {
	t.Parallel()
	w := newApprovalsWorld(t)
	w.request(t, "within", "rep-a", 50, w.limit)
	w.request(t, "over", "rep-b", 50, w.limit+1)
	w.request(t, "outside", "stranger", 50, w.limit)
	w.request(t, "peer", "rep-a", 20, w.limit)

	require.Equal(t, []string{"within"}, w.box(t, query.BoxToDecide), "limit %d bps", w.limit)
}

// The caller's own request is never theirs to decide, whatever their rank or limit; it is in
// their own box.
func TestApprovals_NeverTheCallersOwn(t *testing.T) {
	t.Parallel()
	w := newApprovalsWorld(t)
	w.request(t, "own", "manager", 50, w.limit)
	w.request(t, "team", "rep-a", 50, w.limit)

	require.Equal(t, []string{"team"}, w.box(t, query.BoxToDecide))
	require.Equal(t, []string{"own"}, w.box(t, query.BoxMine))
}

// The two boxes of the approvals list are two lists to a cursor: a page of the decide box hands out a cursor of the decide box, which the caller's
// own box does not open.
func TestApprovals_EachBoxMintsItsOwnCursor(t *testing.T) {
	t.Parallel()
	w := newApprovalsWorld(t)
	w.request(t, "0197a2c0-0000-7000-8000-00000000000a", "rep-a", 50, w.limit)
	w.request(t, "0197a2c0-0000-7000-8000-00000000000b", "rep-b", 50, w.limit)
	page, err := query.NewListApprovalsHandler(w.reads).Handle(t.Context(), query.ListApprovalsQuery{
		TenantID: w.tid, Caller: w.caller, Box: query.BoxToDecide, Kind: approval.KindDiscount, PageSize: 1,
	})
	require.NoError(t, err)
	require.NotEmpty(t, page.NextCursor)
	_, err = pagination.DecodeFor(page.NextCursor, pagination.BindTenant(pagination.ListOrdersApprovalsToDecide, w.tid), "created:asc", pagination.ValueTime)
	require.NoError(t, err)
	_, err = pagination.DecodeFor(page.NextCursor, pagination.BindTenant(pagination.ListOrdersApprovalsMine, w.tid), "created:asc", pagination.ValueTime)
	require.Error(t, err)
}
