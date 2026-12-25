package ports

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

const dateLayout = "2006-01-02"

// A customer-name search (starts with) needs three characters to narrow a list, and a name is never longer
// than the lead's contact_name (200); 100 is plenty for what a person types into a search box.
const (
	minCustomerQueryChars = 3
	maxCustomerQueryChars = 100
)

func handleListOrders(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		list, ok := ordersListRequest(w, r, log, a)
		if !ok {
			return
		}
		page, err := a.Queries.ListOrdersPage.Handle(r.Context(), list)
		if errors.Is(err, query.ErrCustomerSearchTooBroad) {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeCustomerQueryTooBroad, "that name matches too many customers: type more of it")
			return
		}
		if err != nil {
			internal(w, log, r, "list orders", err)
			return
		}
		out := ListOrdersResponse{Items: make([]OrderDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor, Sort: list.Filter.Sort.String()}
		for _, v := range page.Items {
			out.Items = append(out.Items, orderToDto(v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// ordersListRequest reads one request of the order list as its caller, scope applied: the list's and its
// export's. It answers the problem and reports false on a bad one.
func ordersListRequest(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application) (query.ListOrdersPageQuery, bool) {
	var none query.ListOrdersPageQuery
	effTenant, ok := authn.EffectiveTenantID(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
		return none, false
	}
	p, ok := parseSalesList(w, r, log, ordersSpec, documentnumber.KindSalesOrder, pagination.BindTenant(ordersSpec.Key, effTenant), func(s string) bool { return order.State(s).IsValid() })
	if !ok {
		return none, false
	}
	filter, ok := parseOrderFlags(w, r, log)
	if !ok {
		return none, false
	}
	scope, err := orderScope(r.Context(), a)
	if err != nil {
		internal(w, log, r, "list orders: resolve scope", err)
		return none, false
	}
	filter.Statuses, filter.Sort, filter.CustomerLeadID, filter.Customer = p.statuses, p.sort, p.customerLeadID, p.customer
	filter.AmountMin, filter.AmountMax, filter.NumberSeq = p.amount.Min, p.amount.Max, p.numberSeq
	return query.ListOrdersPageQuery{
		TenantID: tenancy.ID(effTenant),
		Cursor:   p.cursor,
		PageSize: p.pageSize,
		Scope:    scope,
		Filter:   filter,
		Owners:   p.owners,
		Placed:   query.PlacedDays{From: p.placed.From, To: p.placed.To},
	}, true
}

// parseOrderFlags reads the order list's own parameters (stock, invoiced, dispatched) into its filter.
func parseOrderFlags(w http.ResponseWriter, r *http.Request, log *slog.Logger) (query.OrderListFilter, bool) {
	var f query.OrderListFilter
	q := r.URL.Query()
	stock := q.Get("stock")
	if stock != "" && stock != string(order.StockShort) {
		httpanswer.WriteFieldErrors(w, http.StatusBadRequest, errCodeInvalidFilter, map[string][]string{"stock": {"not_allowed"}})
		return f, false
	}
	f.StockShort = stock != ""
	for key, into := range map[string]*bool{"invoiced": &f.Invoiced, "dispatched": &f.Dispatched} {
		on, err := ordersSpec.Flag(q, key)
		if err != nil {
			if !httpanswer.ListQueryProblem(w, err) {
				internal(w, log, r, "list orders: "+key, err)
			}
			return f, false
		}
		*into = on
	}
	return f, true
}

func handleListQuotations(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, ok := quotationsListRequest(w, r, log, a)
		if !ok {
			return
		}
		page, err := a.Queries.ListQuotationsPage.Handle(r.Context(), q)
		if errors.Is(err, query.ErrCustomerSearchTooBroad) {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeCustomerQueryTooBroad, "that name matches too many customers: type more of it")
			return
		}
		if err != nil {
			internal(w, log, r, "list quotations", err)
			return
		}
		out := ListQuotationsResponse{Items: make([]QuotationDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor, Sort: q.Filter.Sort.String()}
		for _, v := range page.Items {
			out.Items = append(out.Items, quotationToDto(v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// quotationsListRequest reads the quotations list's parameters and the caller's lead scope; false when it has answered.
func quotationsListRequest(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application) (query.ListQuotationsPageQuery, bool) {
	var none query.ListQuotationsPageQuery
	effTenant, ok := authn.EffectiveTenantID(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
		return none, false
	}
	p, ok := parseSalesList(w, r, log, quotationsSpec, documentnumber.KindQuotation, pagination.BindTenant(quotationsSpec.Key, effTenant), func(s string) bool { return quotation.State(s).IsValid() })
	if !ok {
		return none, false
	}
	needsApproval, err := quotationsSpec.Flag(r.URL.Query(), "needs_approval")
	if err != nil {
		if !httpanswer.ListQueryProblem(w, err) {
			internal(w, log, r, "list quotations: needs_approval", err)
		}
		return none, false
	}
	scope, err := quotationScope(r.Context(), a)
	if err != nil {
		internal(w, log, r, "list quotations: resolve scope", err)
		return none, false
	}
	return query.ListQuotationsPageQuery{
		TenantID: tenancy.ID(effTenant),
		Cursor:   p.cursor,
		PageSize: p.pageSize,
		Scope:    scope,
		Filter: query.QuotationListFilter{
			Statuses: p.statuses, Sort: p.sort, CustomerLeadID: p.customerLeadID, Customer: p.customer,
			AmountMin: p.amount.Min, AmountMax: p.amount.Max, NumberSeq: p.numberSeq, NeedsApproval: needsApproval,
		},
		Placed: query.PlacedDays{From: p.placed.From, To: p.placed.To},
		Owners: p.owners,
	}, true
}

// parseCustomerFilters reads `customer_lead_id` (a canonical id) and `customer` (a name, 3 to 100 characters).
func parseCustomerFilters(w http.ResponseWriter, q url.Values) (leadID, customer string, ok bool) {
	if raw := strings.TrimSpace(q.Get("customer_lead_id")); raw != "" {
		if leadID, ok = authn.CanonicalID(raw); !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidCustomerLead, "customer_lead_id must be a UUID")
			return "", "", false
		}
	}
	customer, ok = parseCustomerName(w, q)
	return leadID, customer, ok
}

// parseCustomerName reads the `customer` name search; "" when none is typed.
func parseCustomerName(w http.ResponseWriter, q url.Values) (string, bool) {
	raw := strings.TrimSpace(q.Get("customer"))
	switch n := utf8.RuneCountInString(raw); {
	case n == 0:
	case n < minCustomerQueryChars:
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeCustomerQueryTooShort, "customer must be at least 3 characters")
		return "", false
	case n > maxCustomerQueryChars:
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeCustomerQueryTooLong, "customer must be at most 100 characters")
		return "", false
	}
	return raw, true
}
