package ports

import (
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/inventory/app"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

var registerStatuses = []string{query.RegisterStatusSellable, query.RegisterStatusQuarantined, query.RegisterStatusExpired, query.RegisterStatusAll}

const (
	registerSearchMin = 1
	registerSearchMax = 100
)

// parseBatchRegisterQuery reads the batch register's query through its registered spec; a refusal is answered (400) and
// false.
func parseBatchRegisterQuery(w http.ResponseWriter, log *slog.Logger, r *http.Request, tid tenant.ID) (query.ListBatchRegisterQuery, bool) {
	q := r.URL.Query()
	none := query.ListBatchRegisterQuery{}
	fail := func(err error) (query.ListBatchRegisterQuery, bool) {
		if !httpanswer.ListQueryProblem(w, err) {
			log.ErrorContext(r.Context(), "batch register: query", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
		}
		return none, false
	}
	bad := func(detail string) (query.ListBatchRegisterQuery, bool) {
		httpanswer.WriteProblem(w, http.StatusBadRequest, listquery.CodeInvalidFilter, detail)
		return none, false
	}
	opt, err := batchRegisterSpec.ParseSortQuery(q)
	if err != nil {
		return fail(err)
	}
	cursor, err := pagination.DecodeFor(q.Get("cursor"), pagination.BindTenant(pagination.ListInventoryBatches, tid.String()), opt.Sort.String(), opt.Kind)
	if err != nil {
		return fail(err)
	}
	size, ok := httpanswer.PageSize(w, q.Get("page_size"))
	if !ok {
		return none, false
	}
	productID, ok := httpanswer.QueryID(w, "product_id", q.Get("product_id"))
	if !ok {
		return none, false
	}
	statuses, err := batchRegisterSpec.Multi(q, "status", func(v string) bool { return slices.Contains(registerStatuses, v) })
	if err != nil {
		return fail(err)
	}
	if len(statuses) > 1 {
		return bad("status: one value")
	}
	hasStock, err := batchRegisterSpec.Flag(q, "has_stock")
	if err != nil {
		return fail(err)
	}
	expiry, err := batchRegisterSpec.ParseDateRange(q, "expiry")
	if err != nil {
		return fail(err)
	}
	maker, err := batchRegisterSpec.PrefixQuery(q, "maker", registerSearchMin, registerSearchMax)
	if err != nil {
		return fail(err)
	}
	number, err := batchRegisterSpec.PrefixQuery(q, "q", registerSearchMin, registerSearchMax)
	if err != nil {
		return fail(err)
	}
	var within *int
	if raw := q.Get("expiring_within_days"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 || n > product.ExpiryAlertThresholdDaysMax {
			return bad("expiring_within_days: a whole number of days from 0 to " + strconv.Itoa(product.ExpiryAlertThresholdDaysMax))
		}
		within = &n
	}
	out := query.ListBatchRegisterQuery{
		TenantID: tid, Sort: opt.Sort, Cursor: cursor, PageSize: size, ProductID: productID, HasStock: hasStock,
		Maker: strings.ToLower(maker), NumberPrefix: strings.ToLower(number),
		ExpiryFrom: expiry.From, ExpiryTo: expiry.To, ExpiringWithinDays: within,
	}
	if len(statuses) == 1 {
		out.Status = statuses[0]
	}
	return out, true
}

// handleListBatchRegister is GET /inventory/batches?sort=&product_id=&status=&has_stock=&expiring_within_days=&
// expiry_from=&expiry_to=&maker=&q=&cursor=&page_size= (ADR 0089): every batch of the company, soonest expiry first
// by default and the undated ones last.
func handleListBatchRegister(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		lq, ok := parseBatchRegisterQuery(w, log, r, tenant.ID(effTenant))
		if !ok {
			return
		}
		page, err := a.Queries.ListBatchRegister.Handle(r.Context(), lq)
		if err != nil {
			if !httpanswer.ListQueryProblem(w, err) {
				log.ErrorContext(r.Context(), "list batch register failed", "err", err)
				httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			}
			return
		}
		out := ListBatchRegisterResponse{Items: make([]BatchRegisterRowDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor, Sort: lq.Sort.String()}
		for _, v := range page.Items {
			out.Items = append(out.Items, BatchRegisterRowDto{BatchDto: batchViewToDto(v.BatchView), ProductName: v.ProductName})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}
