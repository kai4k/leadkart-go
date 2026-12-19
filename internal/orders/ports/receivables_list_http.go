package ports

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

// maxInvoiceNumberChars bounds the Due list's `number` prefix (GST allows an invoice number of 16).
const maxInvoiceNumberChars = 20

// parseReceivableList reads the Due list's parameters in the shared list grammar (ADR 0089). It answers 400
// (ProblemDetails with a code naming the parameter) and reports false on the first bad one. The caller fills in the
// tenant and scope.
func parseReceivableList(w http.ResponseWriter, r *http.Request, log *slog.Logger, bind pagination.Binding) (query.ListReceivablesPageQuery, bool) {
	q := r.URL.Query()
	var p query.ListReceivablesPageQuery
	refused := func(err error) bool {
		if err == nil {
			return false
		}
		if !httpanswer.ListQueryProblem(w, err) {
			internal(w, log, r, "parse list query", err)
		}
		return true
	}
	bad := func(code, message string) (query.ListReceivablesPageQuery, bool) {
		httpanswer.WriteProblem(w, http.StatusBadRequest, code, message)
		return p, false
	}
	opt, err := receivablesSpec.ParseSortQuery(q)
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
	p.Status = receivable.Status(strings.TrimSpace(q.Get("status")))
	if p.Status != "" && !p.Status.IsValid() {
		return bad(errCodeInvalidStatusFilter, "status is not a known state")
	}
	p.Bucket = receivable.Bucket(strings.TrimSpace(q.Get("bucket")))
	if p.Bucket != "" && !p.Bucket.IsValid() {
		return bad(errCodeInvalidBucketFilter, "bucket is not a known ageing bucket")
	}
	p.Missing = strings.TrimSpace(q.Get("missing"))
	if p.CustomerLeadID, p.Customer, ok = parseCustomerFilters(w, q); !ok {
		return p, false
	}
	p.Issued, err = receivablesSpec.ParseDateRange(q, "issued")
	if refused(err) {
		return p, false
	}
	p.Outstanding, err = receivablesSpec.ParseAmountRange(q, "outstanding")
	if refused(err) {
		return p, false
	}
	p.ChequeInHand, err = receivablesSpec.Flag(q, "cheque_in_hand")
	if refused(err) {
		return p, false
	}
	p.Owners, err = receivablesSpec.Owners(q)
	if refused(err) {
		return p, false
	}
	if p.Owners.Unassigned {
		return bad(listquery.CodeInvalidFilter, "owner: a member id")
	}
	p.Number, err = receivablesSpec.PrefixQuery(q, "number", 1, maxInvoiceNumberChars)
	if refused(err) {
		return p, false
	}
	return p, true
}
