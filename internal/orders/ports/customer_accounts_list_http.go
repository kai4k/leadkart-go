package ports

import (
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
)

// gstinChars is the length of a GSTIN: the search is exact.
const gstinChars = 15

// parseCustomerAccountList reads the customers list's parameters in the shared list grammar (ADR 0089). It answers 400
// and reports false on the first bad one. The caller fills in the tenant and scope.
func parseCustomerAccountList(w http.ResponseWriter, r *http.Request, log *slog.Logger, bind pagination.Binding) (query.ListCustomerAccountsQuery, bool) {
	q := r.URL.Query()
	var p query.ListCustomerAccountsQuery
	refused := func(err error) bool {
		if err == nil {
			return false
		}
		if !httpanswer.ListQueryProblem(w, err) {
			internal(w, log, r, "parse list query", err)
		}
		return true
	}
	bad := func(message string) (query.ListCustomerAccountsQuery, bool) {
		httpanswer.WriteProblem(w, http.StatusBadRequest, listquery.CodeInvalidFilter, message)
		return p, false
	}
	opt, err := customersSpec.ParseSortQuery(q)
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
	p.Hold = strings.TrimSpace(q.Get("hold"))
	if p.Hold != "" && !customeraccount.Hold(p.Hold).IsValid() {
		return bad("hold: auto, on or off")
	}
	p.OverLimit, err = customersSpec.Flag(q, "over_limit")
	if refused(err) {
		return p, false
	}
	p.HasOverdue, err = customersSpec.Flag(q, "has_overdue")
	if refused(err) {
		return p, false
	}
	p.Owners, err = customersSpec.Owners(q)
	if refused(err) {
		return p, false
	}
	if p.Owners.Unassigned {
		return bad("owner: a member id")
	}
	if p.Search, ok = parseCustomerSearch(w, q, refused); !ok {
		return p, false
	}
	return p, true
}

// parseCustomerSearch reads the one of customer, phone and gstin the list searches by; refused answers a bad value.
func parseCustomerSearch(w http.ResponseWriter, q url.Values, refused func(error) bool) (query.CustomerSearch, bool) {
	var s query.CustomerSearch
	var ok bool
	if s.Name, ok = parseCustomerName(w, q); !ok {
		return s, false
	}
	phone, err := listquery.ParsePhone(q.Get("phone"))
	if refused(err) {
		return s, false
	}
	if phone.Digits != "" {
		s.Phone = strings.TrimSpace(q.Get("phone"))
	}
	gstin, err := customersSpec.PrefixQuery(q, "gstin", gstinChars, gstinChars)
	if refused(err) {
		return s, false
	}
	s.GSTIN = strings.ToUpper(gstin)
	if (s.Name != "" && (s.Phone != "" || s.GSTIN != "")) || (s.Phone != "" && s.GSTIN != "") {
		httpanswer.WriteProblem(w, http.StatusBadRequest, listquery.CodeInvalidFilter, "customer, phone and gstin are searched one at a time")
		return s, false
	}
	return s, true
}
