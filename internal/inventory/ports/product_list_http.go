package ports

import (
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/lifecycle"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/app"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// hsnPrefixMax is the longest HSN code.
const hsnPrefixMax = 8

// parseProductListQuery reads the medicine list's query through its registered spec; a refusal is answered (400) and
// false.
func parseProductListQuery(w http.ResponseWriter, log *slog.Logger, r *http.Request, tid tenancy.ID) (query.ListProductsPageQuery, bool) {
	q := r.URL.Query()
	none := query.ListProductsPageQuery{}
	fail := func(err error) (query.ListProductsPageQuery, bool) {
		if !httpanswer.ListQueryProblem(w, err) {
			log.ErrorContext(r.Context(), "product list: query", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
		}
		return none, false
	}
	bad := func(code, detail string) (query.ListProductsPageQuery, bool) {
		httpanswer.WriteProblem(w, http.StatusBadRequest, code, detail)
		return none, false
	}
	opt, err := productListSpec.ParseSortQuery(q)
	if err != nil {
		return fail(err)
	}
	// stock value is quantity times purchase price: its order (and its cursor) would give the price away
	if opt.Sort.Key == "stock_value" && !authn.Satisfies(r.Context(), permission.IdentityPermissions.Purchase.Bills.Read) {
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeForbidden, "sorting by stock value needs purchase.bills.read")
		return none, false
	}
	cursor, err := pagination.DecodeFor(q.Get("cursor"), pagination.BindTenant(pagination.ListInventoryProducts, tid), opt.Sort.String(), opt.Kind)
	if err != nil {
		return fail(err)
	}
	size, ok := httpanswer.PageSize(w, q.Get("page_size"))
	if !ok {
		return none, false
	}
	status, ok := lifecycle.ParseStatusFilter(q.Get("status"))
	if !ok {
		return bad(ErrCodeInvalidStatusFilter, "status must be one of active, inactive, all")
	}
	// A filter is text sent to PostgreSQL, which cannot take U+0000 (%00).
	for _, name := range []string{"dosage_form", "manufacturer", "search"} {
		for _, v := range q[name] {
			if strings.IndexByte(v, 0) >= 0 {
				return bad(ErrCodeInvalidQuery, name+" must not contain the NUL character")
			}
		}
	}
	missing, ok := missingFilter(q.Get("missing"))
	if !ok {
		return bad(ErrCodeInvalidMissingFilter,
			"missing must be a product field ("+strings.Join(product.GapFields(), ", ")+") or batch.<field> ("+strings.Join(batch.GapFields(), ", ")+")")
	}
	filter := query.ProductListFilter{Status: status, Search: strings.TrimSpace(q.Get("search")), Missing: missing}
	if errs := productStockFilters(q, &filter); errs != nil {
		httpanswer.WriteFieldErrors(w, http.StatusBadRequest, ErrCodeInvalidQuery, errs)
		return none, false
	}
	if err := productSetFilters(q, &filter); err != nil {
		return fail(err)
	}
	if len(q["hsn"]) > 1 {
		return bad(listquery.CodeInvalidFilter, "hsn: one value")
	}
	hsn, err := productListSpec.Multi(q, "hsn", isHSNPrefix)
	if err != nil {
		return fail(err)
	}
	if len(hsn) == 1 {
		filter.HSNPrefix = hsn[0]
	}
	if filter.OutOfStock, err = productListSpec.Flag(q, "out_of_stock"); err != nil {
		return fail(err)
	}
	if filter.OwnBrand, err = productListSpec.Flag(q, "own_brand"); err != nil {
		return fail(err)
	}
	return query.ListProductsPageQuery{TenantID: tid, Sort: opt.Sort, Cursor: cursor, PageSize: size, Filter: filter}, true
}

// productSetFilters reads the filters that take several values (the parameter repeated), lower-cased.
func productSetFilters(q url.Values, f *query.ProductListFilter) error {
	text := func(string) bool { return true }
	for _, s := range []struct {
		key   string
		valid func(string) bool
		into  *[]string
	}{
		{"category", text, &f.Categories},
		{"dosage_form", text, &f.DosageForms},
		{"manufacturer", text, &f.Manufacturers},
		{"schedule", isID, &f.ScheduleClassIDs},
		{"gst_rate", isID, &f.GSTRateIDs},
	} {
		values, err := productListSpec.Multi(q, s.key, s.valid)
		if err != nil {
			return err
		}
		for i := range values {
			values[i] = strings.ToLower(values[i])
		}
		*s.into = values
	}
	return nil
}

func isID(v string) bool { return len(v) == 36 && uuid.Validate(v) == nil }

func isHSNPrefix(v string) bool {
	return len(v) <= hsnPrefixMax && strings.Trim(v, "0123456789") == ""
}

// handleListProducts is GET /inventory/products (ADR 0089).
func handleListProducts(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		_, ok = authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		lq, ok := parseProductListQuery(w, log, r, tenancy.ID(effTenant))
		if !ok {
			return
		}
		page, err := a.Queries.ListProductsPage.Handle(r.Context(), lq)
		if err != nil {
			if !httpanswer.ListQueryProblem(w, err) {
				log.ErrorContext(r.Context(), "list products failed", "err", err)
				httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			}
			return
		}
		out := ListProductsResponse{Items: make([]ProductDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor, Sort: lq.Sort.String()}
		for _, v := range page.Items {
			out.Items = append(out.Items, productViewToDto(v))
		}
		// The status chips' counts ride the FIRST page only (no cursor).
		if lq.Cursor.ID == "" {
			counts, cerr := a.Queries.CountProductsByStatus.Handle(r.Context(), query.CountProductsByStatusQuery{TenantID: lq.TenantID})
			if cerr != nil {
				log.ErrorContext(r.Context(), "count products by status failed", "err", cerr)
				httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
				return
			}
			out.StatusCounts = &counts
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}
