package ports

import (
	"net/http"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// The supplier payments list's query vocabulary (ADR 0089): the derived statuses a payment really has, the methods one is
// recorded with, and the shortest and longest search.
var (
	// paymentStatuses are the values of the status filter. cancelled: kept with its number, its money no longer counts;
	// applied: nothing left on account (all of it set against bills and opening payables); unapplied: all of it still on
	// account; partly_applied: some used and some left.
	paymentStatuses = []string{"cancelled", "applied", "unapplied", "partly_applied"}
	// paymentMethods are the methods a supplier payment is recorded with.
	paymentMethods = []string{"neft", "rtgs", "upi", "cheque", "cash"}
)

const (
	paymentSearchMin = 2
	paymentSearchMax = 100
)

// parsePaymentsQuery reads the payments list's query through its registered spec; a refusal is answered (400) and false.
func (s server) parsePaymentsQuery(w http.ResponseWriter, r *http.Request, tid tenancy.ID) (query.ListPaymentsQuery, bool) {
	q := r.URL.Query()
	fail := func(err error) (query.ListPaymentsQuery, bool) {
		if !httpanswer.ListQueryProblem(w, err) {
			s.fail(w, r, err, "list payments: query")
		}
		return query.ListPaymentsQuery{}, false
	}
	opt, err := paymentsSpec.ParseSortQuery(q)
	if err != nil {
		return fail(err)
	}
	size, ok := httpanswer.PageSize(w, q.Get("page_size"))
	if !ok {
		return query.ListPaymentsQuery{}, false
	}
	supplierID, ok := optionalID(w, r, "supplier_id")
	if !ok {
		return query.ListPaymentsQuery{}, false
	}
	statuses, err := paymentsSpec.Multi(q, "status", func(v string) bool { return slices.Contains(paymentStatuses, v) })
	if err != nil {
		return fail(err)
	}
	methods, err := paymentsSpec.Multi(q, "method", func(v string) bool { return slices.Contains(paymentMethods, v) })
	if err != nil {
		return fail(err)
	}
	paid, err := paymentsSpec.ParseDateRange(q, "paid")
	if err != nil {
		return fail(err)
	}
	text, err := paymentsSpec.PrefixQuery(q, "q", paymentSearchMin, paymentSearchMax)
	if err != nil {
		return fail(err)
	}
	filter := query.PaymentFilter{SupplierID: supplierID, Statuses: statuses, Methods: methods, PaidFrom: paid.From, PaidTo: paid.To}
	cursor, err := pagination.DecodeFor(q.Get("cursor"), filter.Filtered(pagination.BindTenant(pagination.ListPurchasePayments, tid), text), opt.Sort.String(), opt.Kind)
	if err != nil {
		return fail(err)
	}
	return query.ListPaymentsQuery{Sort: opt.Sort, Cursor: cursor, PageSize: size, Q: text, Filter: filter}, true
}

// listPayments is GET /purchase/payments?sort=&status=&method=&paid_from=&paid_to=&q=&supplier_id=&cursor=&page_size=
// (ADR 0089): in the sort's order (the payment's date, newest first, by default).
func (s server) listPayments(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	lq, ok := s.parsePaymentsQuery(w, r, tid)
	if !ok {
		return
	}
	lq.TenantID = tid
	page, err := s.a.Queries.ListPayments.Handle(r.Context(), lq)
	if err != nil {
		s.fail(w, r, err, "list payments")
		return
	}
	l := listOf(page, paymentRowDto)
	writeOK(w, SortedListResponse[PaymentRowDto]{Items: l.Items, HasMore: l.HasMore, NextCursor: l.NextCursor, Sort: lq.Sort.String()})
}

// supplierPaymentsListRequest is [server.parsePaymentsQuery] for the signed-in company.
func (s server) supplierPaymentsListRequest(w http.ResponseWriter, r *http.Request) (query.ListPaymentsQuery, bool) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return query.ListPaymentsQuery{}, false
	}
	q, ok := s.parsePaymentsQuery(w, r, tid)
	q.TenantID = tid
	return q, ok
}
