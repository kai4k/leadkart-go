package ports

import (
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// parseApprovalList reads the approvals list's sort, cursor, page size and filters (box and kind are read by the
// handler). It answers 400 (ProblemDetails with a code naming the parameter) and reports false on the first bad one.
func parseApprovalList(w http.ResponseWriter, r *http.Request, log *slog.Logger, bind pagination.Binding) (query.ListApprovalsQuery, bool) {
	q := r.URL.Query()
	var p query.ListApprovalsQuery
	refused := func(err error) bool {
		if err == nil {
			return false
		}
		if !httpanswer.ListQueryProblem(w, err) {
			internal(w, log, r, "parse list query", err)
		}
		return true
	}
	opt, err := approvalsSpec.ParseSortQuery(q)
	if refused(err) {
		return p, false
	}
	p.Sort = opt.Sort
	p.Cursor, err = pagination.DecodeFor(q.Get("cursor"), bind, opt.Sort.String(), opt.Kind)
	if refused(err) {
		return p, false
	}
	var ok bool
	if p.PageSize, ok = httpanswer.PageSize(w, q.Get("page_size")); !ok {
		return p, false
	}
	p.Requesters, err = approvalsSpec.Members(q, "requester")
	if refused(err) {
		return p, false
	}
	created, err := approvalsSpec.ParseDateRange(q, "created")
	if refused(err) {
		return p, false
	}
	p.Created = query.PlacedDays{From: created.From, To: created.To}
	return p, true
}
