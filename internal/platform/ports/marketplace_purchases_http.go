package ports

import (
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/platform/app"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// handleListPurchases pages the company's purchases (My purchases): the caller holds marketplace.purchases.read, so every
// member's. A failed purchase is listed with its failure_code and no lead. An operator's X-Tenant-Id reads the scoped company's.
func handleListPurchases(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		sort, err := purchasesSpec.ParseSortQuery(q)
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		filter, err := parsePurchaseFilter(q)
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		tenant, only, ok := readScope(w, r)
		if !ok {
			return
		}
		cursor, err := pagination.DecodeBound(q.Get("cursor"), query.PurchasesCursorBind(tenant, only), sort.Sort.String(), sort.Kind)
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		pageSize, ok := parsePageSize(w, r)
		if !ok {
			return
		}
		page, err := a.Queries.ListPurchases.Handle(r.Context(), query.ListPurchasesQuery{
			TenantID: tenant, OnlyMember: only, Sort: sort.Sort, Filter: filter, Cursor: cursor, PageSize: pageSize,
		})
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		out := ListPurchasesResponse{Items: make([]PurchaseDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor, Sort: sort.Sort.String()}
		for _, v := range page.Items {
			out.Items = append(out.Items, purchaseDtoOf(v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// parsePurchaseFilter reads the filters of My purchases; a value the list does not filter by is 400.
func parsePurchaseFilter(q url.Values) (query.PurchaseFilter, error) {
	s := purchasesSpec
	var f query.PurchaseFilter
	var err error
	if f.States, err = s.Multi(q, "state", func(v string) bool {
		switch platformlead.PurchaseState(v) {
		case platformlead.PurchasePending, platformlead.PurchaseConfirmed, platformlead.PurchaseFailed:
			return true
		}
		return false
	}); err != nil {
		return f, err
	}
	if f.PricingModes, err = s.Multi(q, "pricing_mode", func(v string) bool {
		return v == string(leadaccount.ModePaid) || v == string(leadaccount.ModeComplimentary)
	}); err != nil {
		return f, err
	}
	if f.Tiers, err = s.Multi(q, "tier", func(v string) bool { return platformlead.Tier(v).IsValid() }); err != nil {
		return f, err
	}
	dates, err := s.ParseDateRange(q, "purchased")
	if err != nil {
		return f, err
	}
	f.From, f.To = istInstants(dates)
	raw, err := s.PrefixQuery(q, "q", 2, 100)
	if err != nil {
		return f, err
	}
	f.Q = searchTokens(raw)
	return f, nil
}

// istInstants turns an inclusive range of civil dates into the half-open instants [from, to) of the IST business days
// they name (design call 25); an open end stays open.
func istInstants(d listquery.DateRange) (from, to *time.Time) {
	if d.From != nil {
		t := leadaccount.BusinessDayStart(*d.From)
		from = &t
	}
	if d.To != nil {
		t := leadaccount.BusinessDayStart(d.To.AddDate(0, 0, 1))
		to = &t
	}
	return from, to
}
