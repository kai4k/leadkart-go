package ports

import (
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
)

// salesList is a quotation or order list request in the shared list grammar (ADR 0089).
type salesList struct {
	sort           listquery.Sort
	cursor         pagination.Cursor
	pageSize       int
	statuses       []string
	customerLeadID string
	customer       string // starts-with customer-name search (LB-10)
	placed         listquery.DateRange
	owners         listquery.OwnerQuery
	amount         listquery.AmountRange
	numberSeq      *int64
}

// maxNumberQueryChars bounds the `number` parameter: a prefix, a dash and a counter.
const maxNumberQueryChars = 20

// parseSalesList reads the parameters the quotation and order lists share through spec. It answers 400 (ProblemDetails
// with a code naming the parameter) and reports false on the first bad one. kind is the document the `number` filter
// names, validState judges each status value against the aggregate's own states.
func parseSalesList(w http.ResponseWriter, r *http.Request, log *slog.Logger, spec *listquery.ListSpec, kind documentnumber.Kind, bind pagination.Binding, validState func(string) bool) (salesList, bool) {
	q := r.URL.Query()
	var p salesList
	refused := func(err error) bool {
		if err == nil {
			return false
		}
		if !httpanswer.ListQueryProblem(w, err) {
			internal(w, log, r, "parse list query", err)
		}
		return true
	}
	opt, err := spec.ParseSortQuery(q)
	if refused(err) {
		return p, false
	}
	p.sort = opt.Sort
	p.cursor, err = pagination.DecodeFor(q.Get("cursor"), bind, opt.Sort.String(), opt.Kind)
	if refused(err) {
		return p, false
	}
	var ok bool
	if p.pageSize, ok = httpanswer.PageSize(w, q.Get("page_size")); !ok {
		return p, false
	}
	for _, s := range q["status"] {
		if s = strings.TrimSpace(s); s != "" && !validState(s) {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidStatusFilter, "status is not a known state")
			return p, false
		}
	}
	p.statuses, err = spec.Multi(q, "status", validState)
	if refused(err) {
		return p, false
	}
	if raw := strings.TrimSpace(q.Get("customer_lead_id")); raw != "" {
		if p.customerLeadID, ok = authn.CanonicalID(raw); !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidCustomerLead, "customer_lead_id must be a UUID")
			return p, false
		}
	}
	if raw := strings.TrimSpace(q.Get("customer")); raw != "" {
		switch n := utf8.RuneCountInString(raw); {
		case n < minCustomerQueryChars:
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeCustomerQueryTooShort, "customer must be at least 3 characters")
			return p, false
		case n > maxCustomerQueryChars:
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeCustomerQueryTooLong, "customer must be at most 100 characters")
			return p, false
		}
		p.customer = raw
	}
	p.placed, err = spec.ParseDateRange(q, "placed")
	if refused(err) {
		return p, false
	}
	p.owners, err = spec.Owners(q)
	if refused(err) {
		return p, false
	}
	if p.owners.Unassigned {
		httpanswer.WriteProblem(w, http.StatusBadRequest, listquery.CodeInvalidFilter, "owner: a member id")
		return p, false
	}
	p.amount, err = spec.ParseAmountRange(q, "amount")
	if refused(err) {
		return p, false
	}
	if p.numberSeq, ok = parseNumberSeq(w, q, spec, kind, refused); !ok {
		return p, false
	}
	return p, true
}

// parseNumberSeq reads `number` as the stored sequence of a document of kind: nil when the filter is off.
func parseNumberSeq(w http.ResponseWriter, q url.Values, spec *listquery.ListSpec, kind documentnumber.Kind, refused func(error) bool) (*int64, bool) {
	number, err := spec.PrefixQuery(q, "number", 1, maxNumberQueryChars)
	if refused(err) {
		return nil, false
	}
	if number == "" {
		return nil, true
	}
	seq, ok := documentnumber.Parse(kind, number)
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, listquery.CodeInvalidFilter, "number: a document number, such as "+documentnumber.Format(kind, 42))
		return nil, false
	}
	return &seq, true
}
