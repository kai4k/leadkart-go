package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pagination/bindtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval/approvaltest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/writeoff"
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
	tid    tenancy.ID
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
		tid:  tenancy.ID("0197a2c0-0000-7000-8000-0000000000bb"),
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
		Requester: memberid.ID(requester), RequesterRank: rank,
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

func (w *approvalsWorld) requestAt(t *testing.T, id, requester string, at time.Time) {
	t.Helper()
	r, err := approval.New(approval.NewInput{
		ID: approval.ID(id), TenantID: w.tid, Kind: approval.KindDiscount,
		Subject:        approval.Subject{QuotationID: "q-" + id, RevisionNumber: 1, Ref: "QT-0001", CustomerLeadID: "lead"},
		RequestedValue: w.limit, Requester: memberid.ID(requester), RequesterRank: 50,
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

// LF-SB-2 (I1): the lists whose cursor this package mints over a reader the test injects (the handler is the mint, the reader only supplies rows)
// each issue a next_cursor that opens under their own list key and the caller's tenant: a handler that minted another list's key, or another
// scope, would answer 400 on its second page and no unit test of one page would see it.

type twoCheques struct{ fakeChequeReader }

// CountCheques satisfies the reader; no test here counts.
func (*twoCheques) CountCheques(context.Context, tenancy.ID, query.ChequeFilter, int) (int, error) {
	return 0, nil
}

func (*twoCheques) ListCheques(_ context.Context, tid tenancy.ID, _ query.ChequeFilter, _ pagination.Cursor, _ int) ([]*cheque.Cheque, error) {
	at := time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)
	mk := func(back time.Duration) *cheque.Cheque {
		return cheque.UnmarshalFromDB(cheque.Snapshot{ID: cheque.ID(uuid.NewString()), TenantID: tid, CustomerLeadID: uuid.NewString(), Number: "004701",
			AmountPaise: 100, ChequeDate: at.Add(-back), ReceivedOn: at, State: cheque.StateInHand})
	}
	return []*cheque.Cheque{mk(0), mk(time.Hour)}, nil
}

func TestListChequesPage_TheCursorItIssuesOpensUnderItsOwnList(t *testing.T) {
	t.Parallel()
	h := query.NewListChequesPageHandler(&twoCheques{}, &leadsFake{}, query.WithPolicy(fixedPolicy{offset: 330}), query.WithClock(func() time.Time { return receiptsClock }))
	page, err := h.Handle(t.Context(), query.ListChequesPageQuery{TenantID: recTenant, Scope: leadscope.All(), PageSize: 1})
	require.NoError(t, err)
	require.True(t, page.HasMore)
	bindtest.OpensFor(t, page.NextCursor, pagination.BindTenant(pagination.ListOrdersCheques, recTenant), "cheque_date:asc", pagination.ValueTime)
}

func TestListReceivablesPage_TheCursorItIssuesOpensUnderItsOwnList(t *testing.T) {
	t.Parallel()
	rows := &fakeReceivables{rows: []query.ReceivableView{{InvoiceID: uuid.NewString(), DocumentID: uuid.NewString(), DueOn: d("2026-12-09"), OutstandingPaise: 100}, {InvoiceID: uuid.NewString(), DocumentID: uuid.NewString(), DueOn: d("2026-12-10"), OutstandingPaise: 100}}}
	h := query.NewListReceivablesPageHandler(rows, &leadsFake{}, query.WithPolicy(fixedPolicy{soon: 3}), query.WithClock(func() time.Time { return receiptsClock }))
	page, err := h.Handle(t.Context(), query.ListReceivablesPageQuery{TenantID: recTenant, Scope: leadscope.All(), PageSize: 1})
	require.NoError(t, err)
	require.True(t, page.HasMore)
	bindtest.OpensFor(t, page.NextCursor, pagination.BindTenant(pagination.ListOrdersReceivables, recTenant), "due:asc", pagination.ValueTime)
}

func TestListCustomerAccounts_TheCursorItIssuesOpensUnderItsOwnList(t *testing.T) {
	t.Parallel()
	rows := &accountsListFake{rows: []query.CustomerAccountRow{{CustomerLeadID: uuid.NewString(), OutstandingPaise: 500, SortDueOn: receiptsClock}, {CustomerLeadID: uuid.NewString(), OutstandingPaise: 400, SortDueOn: receiptsClock}}}
	h := query.NewListCustomerAccountsHandler(rows, &leadsFake{}, query.WithPolicy(fixedPolicy{offset: 330}))
	page, err := h.Handle(t.Context(), query.ListCustomerAccountsQuery{TenantID: scopeTenant, PageSize: 1, Scope: leadscope.All()})
	require.NoError(t, err)
	require.True(t, page.HasMore)
	bindtest.OpensFor(t, page.NextCursor, pagination.BindTenant(pagination.ListOrdersCustomerAccounts, scopeTenant), "oldest_due:asc", pagination.ValueTime)

	page, err = h.Handle(t.Context(), query.ListCustomerAccountsQuery{TenantID: scopeTenant, PageSize: 1, Scope: leadscope.All(), Sort: query.CustomerOutstandingSort})
	require.NoError(t, err)
	require.True(t, rows.got.ByOutstanding)
	cur := bindtest.OpensFor(t, page.NextCursor, pagination.BindTenant(pagination.ListOrdersCustomerAccounts, scopeTenant), "outstanding:desc", pagination.ValueNum)
	require.Equal(t, int64(500), *cur.Num)
}

type twoWriteOffs struct{ order *order.Order }

func (w twoWriteOffs) GetByID(context.Context, tenancy.ID, order.ID) (*order.Order, error) {
	return w.order, nil
}

func (twoWriteOffs) ListByOrder(_ context.Context, tid tenancy.ID, orderID string, _ pagination.Cursor, _ int) ([]*writeoff.WriteOff, error) {
	at := time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)
	mk := func(seq int64) *writeoff.WriteOff {
		return writeoff.UnmarshalFromDB(writeoff.Snapshot{ID: writeoff.ID(uuid.NewString()), TenantID: tid, OrderID: orderID, InvoiceID: uuid.NewString(), NumberSeq: seq,
			AmountPaise: 100, Reason: "a reason that is long enough", IssuedBy: memberid.ID(uuid.NewString()), IssuedAt: at.Add(time.Duration(seq) * time.Hour)})
	}
	return []*writeoff.WriteOff{mk(1), mk(2)}, nil
}

func TestListWriteOffsByOrder_TheCursorItIssuesOpensUnderItsOwnList(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(uuid.NewString())
	o, err := order.New(order.NewInput{NumberSeq: 1, ID: order.ID(uuid.NewString()), TenantID: tid, ApprovedQuotationID: quotation.ID(uuid.NewString()),
		CustomerLeadID: quotation.CustomerLeadID(uuid.NewString()), ConfirmedItems: []quotation.LineItem{{ProductID: uuid.NewString(), SKU: "S", Quantity: 1,
			UnitMrpPaise: 100_000, UnitSalePaise: 100_000, HSN: "30049099"}},
		CreatedByMembershipID: memberid.ID(uuid.NewString()), Now: receiptsClock, TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within})
	require.NoError(t, err)
	w := twoWriteOffs{order: o}
	h := query.NewListWriteOffsByOrderHandler(w, w, &leadsFake{})
	page, err := h.Handle(t.Context(), query.ListWriteOffsByOrderQuery{TenantID: tid, OrderID: o.ID(), Scope: leadscope.All(), PageSize: 1})
	require.NoError(t, err)
	require.True(t, page.HasMore)
	bindtest.Opens(t, page.NextCursor, pagination.BindTenant(pagination.ListOrdersWriteOffs, tid))
}
