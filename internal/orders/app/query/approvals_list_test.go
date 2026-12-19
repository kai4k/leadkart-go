package query_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
)

func (w *approvalsWorld) requestAt(t *testing.T, id, requester string, at time.Time) {
	t.Helper()
	r, err := approval.New(approval.NewInput{
		ID: approval.ID(id), TenantID: w.tid, Kind: approval.KindDiscount,
		Subject:        approval.Subject{QuotationID: "q-" + id, RevisionNumber: 1, Ref: "QT-0001", CustomerLeadID: "lead"},
		RequestedValue: w.limit, Requester: membership.ID(requester), RequesterRank: 50,
		Reason: "matching the distributor's rate", Now: at,
	})
	require.NoError(t, err)
	require.NoError(t, w.repo.Add(t.Context(), r))
}

func (w *approvalsWorld) list(t *testing.T, q query.ListApprovalsQuery) pagination.Page[query.ApprovalView] {
	t.Helper()
	q.TenantID, q.Caller, q.Kind = w.tid, w.caller, approval.KindDiscount
	page, err := query.NewListApprovalsHandler(w.reads).Handle(t.Context(), q)
	require.NoError(t, err)
	return page
}

func approvalIDs(page pagination.Page[query.ApprovalView]) []string {
	ids := make([]string, 0, len(page.Items))
	for _, v := range page.Items {
		ids = append(ids, v.ID)
	}
	return ids
}

const (
	apprMon = "0197a2c0-0000-7000-8000-000000000001"
	apprTue = "0197a2c0-0000-7000-8000-000000000002"
	apprWed = "0197a2c0-0000-7000-8000-000000000003"
)

// threeDays seeds one request a day, at noon UTC on 2026-11-02..04.
func threeDays(t *testing.T) *approvalsWorld {
	t.Helper()
	w := newApprovalsWorld(t)
	w.requestAt(t, apprMon, "rep-a", time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC))
	w.requestAt(t, apprTue, "rep-b", time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC))
	w.requestAt(t, apprWed, "rep-a", time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC))
	return w
}

func TestApprovalList_LongestWaitingFirstByDefault(t *testing.T) {
	t.Parallel()
	w := threeDays(t)

	require.Equal(t, []string{apprMon, apprTue, apprWed}, approvalIDs(w.list(t, query.ListApprovalsQuery{Box: query.BoxToDecide})))
	require.Equal(t, []string{apprWed, apprTue, apprMon},
		approvalIDs(w.list(t, query.ListApprovalsQuery{Box: query.BoxToDecide, Sort: query.ApprovalSortNewest})))
}

func TestApprovalList_RequesterNarrowsTheBox(t *testing.T) {
	t.Parallel()
	w := threeDays(t)
	w.requestAt(t, "0197a2c0-0000-7000-8000-000000000004", "stranger", time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC))
	get := func(box string, who ...string) []string {
		return approvalIDs(w.list(t, query.ListApprovalsQuery{Box: box, Requesters: who}))
	}

	require.Equal(t, []string{apprTue}, get(query.BoxToDecide, "rep-b"))
	require.Empty(t, get(query.BoxToDecide, "stranger"), "outside the team is an empty page, not a wider one")
	require.Empty(t, get(query.BoxMine, "rep-a"), "the own box holds only the caller's requests")
}

// The days are business days (IST, from the company's policy), on both sorts.
func TestApprovalList_AskedDays(t *testing.T) {
	t.Parallel()
	w := threeDays(t)
	tue := time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)
	for _, sort := range []bool{false, true} {
		q := query.ListApprovalsQuery{Box: query.BoxToDecide, Created: query.PlacedDays{From: &tue, To: &tue}}
		if sort {
			q.Sort = query.ApprovalSortNewest
		}
		require.Equal(t, []string{apprTue}, approvalIDs(w.list(t, q)), "newest first: %v", sort)
	}
}
