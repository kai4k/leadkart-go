package ports

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// listParams is the part of a list request both lists share.
type listParams struct {
	cursor         pagination.Cursor
	pageSize       int
	state          string
	customerLeadID string
	customer       string     // starts-with customer-name search (LB-10)
	placedFrom     *time.Time // a business day, inclusive (RW2-3)
	placedTo       *time.Time // a business day, inclusive
}

const dateLayout = "2006-01-02"

// A customer-name search (starts with) needs three characters to narrow a list, and a name is never longer
// than the lead's contact_name (200); 100 is plenty for what a person types into a search box.
const (
	minCustomerQueryChars = 3
	maxCustomerQueryChars = 100
)

// parseListParams reads cursor, page_size, status, customer_lead_id, placed_from
// and placed_to. It answers 400 (ProblemDetails with a code naming the
// parameter) and reports false on the first bad one. validState judges the
// status value against the aggregate's own states. placed_from / placed_to are
// calendar days (YYYY-MM-DD) of the company's business day, both inclusive; the
// query handler turns them into instants with the company's UTC offset (RW2-3).
func parseListParams(w http.ResponseWriter, r *http.Request, bind pagination.Binding, validState func(string) bool) (listParams, bool) {
	q := r.URL.Query()
	var p listParams
	cursor, err := pagination.Decode(q.Get("cursor"), bind) // the UUID id rule lives in Decode (RG2-M6)
	if err != nil {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidCursor, "invalid cursor")
		return p, false
	}
	p.cursor = cursor
	var ok bool
	if p.pageSize, ok = httpanswer.PageSize(w, q.Get("page_size")); !ok {
		return p, false
	}
	if s := strings.TrimSpace(q.Get("status")); s != "" {
		if !validState(s) {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidStatusFilter, "status is not a known state")
			return p, false
		}
		p.state = s
	}
	if p.customerLeadID, p.customer, ok = parseCustomerFilters(w, q); !ok {
		return p, false
	}
	if raw := strings.TrimSpace(q.Get("placed_from")); raw != "" {
		d, perr := time.Parse(dateLayout, raw)
		if perr != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidPlacedFrom, "placed_from must be a date, YYYY-MM-DD")
			return p, false
		}
		p.placedFrom = &d
	}
	if raw := strings.TrimSpace(q.Get("placed_to")); raw != "" {
		d, perr := time.Parse(dateLayout, raw)
		if perr != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidPlacedTo, "placed_to must be a date, YYYY-MM-DD")
			return p, false
		}
		p.placedTo = &d
	}
	if p.placedFrom != nil && p.placedTo != nil && p.placedFrom.After(*p.placedTo) {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidPlacedRange, "placed_from must not be after placed_to")
		return p, false
	}
	return p, true
}

func handleListOrders(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		p, ok := parseSalesList(w, r, log, ordersSpec, documentnumber.KindSalesOrder, pagination.BindTenant(ordersSpec.Key, effTenant), func(s string) bool { return order.State(s).IsValid() })
		if !ok {
			return
		}
		filter, ok := parseOrderFlags(w, r, log)
		if !ok {
			return
		}
		scope, err := orderScope(r.Context(), a)
		if err != nil {
			internal(w, log, r, "list orders: resolve scope", err)
			return
		}
		filter.Statuses, filter.Sort, filter.CustomerLeadID, filter.Customer = p.statuses, p.sort, p.customerLeadID, p.customer
		filter.AmountMin, filter.AmountMax, filter.NumberSeq = p.amount.Min, p.amount.Max, p.numberSeq
		page, err := a.Queries.ListOrdersPage.Handle(r.Context(), query.ListOrdersPageQuery{
			TenantID: tenant.ID(effTenant),
			Cursor:   p.cursor,
			PageSize: p.pageSize,
			Scope:    scope,
			Filter:   filter,
			Owners:   p.owners,
			Placed:   query.PlacedDays{From: p.placed.From, To: p.placed.To},
		})
		if errors.Is(err, query.ErrCustomerSearchTooBroad) {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeCustomerQueryTooBroad, "that name matches too many customers: type more of it")
			return
		}
		if err != nil {
			internal(w, log, r, "list orders", err)
			return
		}
		out := ListOrdersResponse{Items: make([]OrderDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor, Sort: p.sort.String()}
		for _, v := range page.Items {
			out.Items = append(out.Items, orderToDto(v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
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
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		p, ok := parseSalesList(w, r, log, quotationsSpec, documentnumber.KindQuotation, pagination.BindTenant(quotationsSpec.Key, effTenant), func(s string) bool { return quotation.State(s).IsValid() })
		if !ok {
			return
		}
		needsApproval, err := quotationsSpec.Flag(r.URL.Query(), "needs_approval")
		if err != nil {
			if !httpanswer.ListQueryProblem(w, err) {
				internal(w, log, r, "list quotations: needs_approval", err)
			}
			return
		}
		scope, err := quotationScope(r.Context(), a)
		if err != nil {
			internal(w, log, r, "list quotations: resolve scope", err)
			return
		}
		page, err := a.Queries.ListQuotationsPage.Handle(r.Context(), query.ListQuotationsPageQuery{
			TenantID: tenant.ID(effTenant),
			Cursor:   p.cursor,
			PageSize: p.pageSize,
			Scope:    scope,
			Filter: query.QuotationListFilter{
				Statuses: p.statuses, Sort: p.sort, CustomerLeadID: p.customerLeadID, Customer: p.customer,
				AmountMin: p.amount.Min, AmountMax: p.amount.Max, NumberSeq: p.numberSeq, NeedsApproval: needsApproval,
			},
			Placed: query.PlacedDays{From: p.placed.From, To: p.placed.To},
			Owners: p.owners,
		})
		if errors.Is(err, query.ErrCustomerSearchTooBroad) {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeCustomerQueryTooBroad, "that name matches too many customers: type more of it")
			return
		}
		if err != nil {
			internal(w, log, r, "list quotations", err)
			return
		}
		out := ListQuotationsResponse{Items: make([]QuotationDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor, Sort: p.sort.String()}
		for _, v := range page.Items {
			out.Items = append(out.Items, quotationToDto(v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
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
