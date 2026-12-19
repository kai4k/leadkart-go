package ports

import (
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/inventory/app"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

// parseMovementRegisterQuery reads the movement register's query through its registered spec; a refusal is answered
// (400) and false.
func parseMovementRegisterQuery(w http.ResponseWriter, log *slog.Logger, r *http.Request, tid tenant.ID) (query.ListMovementRegisterQuery, bool) {
	q := r.URL.Query()
	none := query.ListMovementRegisterQuery{}
	fail := func(err error) (query.ListMovementRegisterQuery, bool) {
		if !httpanswer.ListQueryProblem(w, err) {
			log.ErrorContext(r.Context(), "movement register: query", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
		}
		return none, false
	}
	opt, err := movementRegisterSpec.ParseSortQuery(q)
	if err != nil {
		return fail(err)
	}
	cursor, err := pagination.DecodeFor(q.Get("cursor"), pagination.BindTenant(pagination.ListInventoryMovements, tid.String()), opt.Sort.String(), opt.Kind)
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
	batchID, ok := httpanswer.QueryID(w, "batch_id", q.Get("batch_id"))
	if !ok {
		return none, false
	}
	types, err := movementRegisterSpec.Multi(q, "type", func(v string) bool { return batch.MovementType(v).IsValid() })
	if err != nil {
		return fail(err)
	}
	occurred, err := movementRegisterSpec.ParseDateRange(q, "occurred")
	if err != nil {
		return fail(err)
	}
	out := query.ListMovementRegisterQuery{
		TenantID: tid, Sort: opt.Sort, Cursor: cursor, PageSize: size, ProductID: productID, BatchID: batchID,
		From: occurred.From, To: occurred.To,
	}
	for _, t := range types {
		out.Types = append(out.Types, batch.MovementType(t))
	}
	return out, true
}

// handleListMovementRegister is GET /inventory/movements?sort=&type=&product_id=&batch_id=&occurred_from=&
// occurred_to=&cursor=&page_size= (ADR 0089): the stock movements of the whole company, newest first by default.
func handleListMovementRegister(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		lq, ok := parseMovementRegisterQuery(w, log, r, tenant.ID(effTenant))
		if !ok {
			return
		}
		page, err := a.Queries.ListMovementRegister.Handle(r.Context(), lq)
		if err != nil {
			if !httpanswer.ListQueryProblem(w, err) {
				log.ErrorContext(r.Context(), "list movement register failed", "err", err)
				httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			}
			return
		}
		out := ListMovementRegisterResponse{Items: make([]MovementRegisterRowDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor, Sort: lq.Sort.String()}
		for _, v := range page.Items {
			out.Items = append(out.Items, MovementRegisterRowDto{MovementDto: movementViewToDto(v.MovementView), BatchNumber: v.BatchNumber, ProductName: v.ProductName})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}
