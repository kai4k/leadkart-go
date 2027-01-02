package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/completenesshttp"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/app"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockchange"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

// AddRoutes registers Inventory HTTP handlers on mux. Mat Ryer 2024
// canon: ports own request/response translation, not the routing
// scheme — composition root chooses the URL space.
//
// verifier + stampValidator gate authenticated routes. When BOTH are
// non-nil the inventory route block registers; (nil, nil) keeps the
// surface unregistered (test fixtures that only exercise unauthenticated
// surface pass nil/nil).
//
// All routes under /api/v1/inventory/* run under TxScopeTenant via the
// JWT-bridge middleware — `app.tenant_id` GUC bound to caller's
// tenant; Postgres RLS does the rest.
//
//nolint:funlen // route table — single-source-of-truth registration list
func AddRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator, exporter *tablehttp.Exporter, requests tablehttp.Requester) {
	if verifier == nil || stampValidator == nil {
		return
	}

	// Per-route permission gates. Catalog gates ride
	// inventory.catalog.{read,manage}; Stock gates ride
	// inventory.stock.{read,manage}. RequirePermission +
	// RequireAnyPermission already compose RequireFreshStamp internally
	// (per Wave 9.2 + ADR 0036) — JWT signature + expiry +
	// security_stamp freshness all run BEFORE the permission check.
	catalogRead := authn.RequireAnyPermission(verifier, stampValidator,
		permission.IdentityPermissions.Inventory.Catalog.Read,
		permission.IdentityPermissions.Inventory.Catalog.Manage)
	catalogManage := authn.RequirePermission(verifier, stampValidator,
		permission.IdentityPermissions.Inventory.Catalog.Manage)
	stockRead := authn.RequireAnyPermission(verifier, stampValidator,
		permission.IdentityPermissions.Inventory.Stock.Read,
		permission.IdentityPermissions.Inventory.Stock.Manage)
	stockManage := authn.RequirePermission(verifier, stampValidator,
		permission.IdentityPermissions.Inventory.Stock.Manage)
	stockBlock := authn.RequirePermission(verifier, stampValidator,
		permission.IdentityPermissions.Inventory.Stock.Block)
	stockUnblock := authn.RequirePermission(verifier, stampValidator,
		permission.IdentityPermissions.Inventory.Stock.Unblock)
	stockApprove := authn.RequirePermission(verifier, stampValidator,
		permission.IdentityPermissions.Inventory.Stock.Approve)
	stockChangeRead := authn.RequireAnyPermission(verifier, stampValidator,
		permission.IdentityPermissions.Inventory.Stock.Read,
		permission.IdentityPermissions.Inventory.Stock.Manage,
		permission.IdentityPermissions.Inventory.Stock.Approve)
	addExportRoutes(mux, log, a, verifier, stampValidator, exporter, requests)
	addReportRoutes(mux, log, a, verifier, stampValidator, exporter, requests)

	// ----- Products -----------------------------------------------------------
	mux.Handle("POST /api/v1/inventory/products",
		catalogManage(handleCreateProduct(log, a)))
	mux.Handle("GET /api/v1/inventory/products",
		catalogRead(handleListProducts(log, a)))
	mux.Handle("GET /api/v1/inventory/products/{productId}",
		catalogRead(handleGetProduct(log, a)))
	mux.Handle("PATCH /api/v1/inventory/products/{productId}",
		catalogManage(handleUpdateProduct(log, a)))
	mux.Handle("POST /api/v1/inventory/products/{productId}/corrections",
		catalogManage(handleCorrectProduct(log, a)))
	mux.Handle("POST /api/v1/inventory/products/{productId}/deactivate",
		catalogManage(handleChangeProductStatus(log, a, false)))
	mux.Handle("POST /api/v1/inventory/products/{productId}/reactivate",
		catalogManage(handleChangeProductStatus(log, a, true)))
	mux.Handle("POST /api/v1/inventory/products/deactivations",
		catalogManage(handleBulkProductState(log, a, false)))
	mux.Handle("POST /api/v1/inventory/products/reactivations",
		catalogManage(handleBulkProductState(log, a, true)))
	mux.Handle("GET /api/v1/inventory/product-categories",
		catalogRead(handleListProductCategories(log, a)))

	// ----- Batches ------------------------------------------------------------
	mux.Handle("POST /api/v1/inventory/products/{productId}/batches",
		stockManage(handleAddBatch(log, a)))
	mux.Handle("GET /api/v1/inventory/products/{productId}/batches",
		stockRead(handleListBatchesForProduct(log, a)))
	mux.Handle("GET /api/v1/inventory/products/{productId}/fefo-batches",
		stockRead(handleFefoBatches(log, a)))
	// The packer manages or only packs orders and need not hold a stock permission.
	picking := authn.RequireAnyPermission(verifier, stampValidator,
		permission.IdentityPermissions.Inventory.Stock.Read,
		permission.IdentityPermissions.Inventory.Stock.Manage,
		permission.IdentityPermissions.Orders.Orders.Manage,
		permission.IdentityPermissions.Orders.Orders.Pack)
	mux.Handle("GET /api/v1/inventory/orders/{orderId}/picking-lines",
		picking(handlePickingList(log, a)))
	mux.Handle("GET /api/v1/inventory/batches",
		stockRead(handleListBatchRegister(log, a)))
	mux.Handle("GET /api/v1/inventory/batches/{batchId}",
		stockRead(handleGetBatch(log, a)))
	mux.Handle("PATCH /api/v1/inventory/batches/{batchId}",
		stockManage(handleFillBatch(log, a)))

	// ----- Write-off and adjustment requests (two people) ----------------------
	mux.Handle("POST /api/v1/inventory/adjustment-requests", authn.RejectTenantScope(stockManage(handleRequestStockChange(log, a))))
	mux.Handle("GET /api/v1/inventory/adjustment-requests", authn.RejectTenantScope(stockChangeRead(handleListStockChanges(log, a))))
	mux.Handle("GET /api/v1/inventory/adjustment-requests/{requestId}", authn.RejectTenantScope(stockChangeRead(handleGetStockChange(log, a))))
	mux.Handle("POST /api/v1/inventory/adjustment-requests/{requestId}/approve", authn.RejectTenantScope(stockApprove(handleDecideStockChange(log, a, approveStockChange))))
	mux.Handle("POST /api/v1/inventory/adjustment-requests/{requestId}/reject", authn.RejectTenantScope(stockApprove(handleDecideStockChange(log, a, rejectStockChange))))
	mux.Handle("POST /api/v1/inventory/adjustment-requests/{requestId}/cancel", authn.RejectTenantScope(stockManage(handleDecideStockChange(log, a, withdrawStockChange))))
	mux.Handle("POST /api/v1/inventory/stock-counts", authn.RejectTenantScope(stockManage(handleStartStockCount(log, a))))
	mux.Handle("GET /api/v1/inventory/stock-counts", authn.RejectTenantScope(stockChangeRead(handleListStockCounts(log, a))))
	mux.Handle("GET /api/v1/inventory/stock-counts/{countId}", authn.RejectTenantScope(stockChangeRead(handleGetStockCount(log, a))))
	mux.Handle("PUT /api/v1/inventory/stock-counts/{countId}/lines", authn.RejectTenantScope(stockManage(handleEnterStockCount(log, a))))
	mux.Handle("POST /api/v1/inventory/stock-counts/{countId}/submissions", authn.RejectTenantScope(stockManage(handleDecideStockCount(log, a, command.SubmitStockCount))))
	mux.Handle("POST /api/v1/inventory/stock-counts/{countId}/reject", authn.RejectTenantScope(stockApprove(handleDecideStockCount(log, a, command.ReturnStockCount))))
	mux.Handle("POST /api/v1/inventory/stock-counts/{countId}/approve", authn.RejectTenantScope(stockApprove(handleDecideStockCount(log, a, command.PostStockCount))))
	mux.Handle("POST /api/v1/inventory/stock-counts/{countId}/reversals", authn.RejectTenantScope(stockManage(handleReverseStockCount(log, a))))
	mux.Handle("POST /api/v1/inventory/stock-counts/{countId}/cancel", authn.RejectTenantScope(stockManage(handleDecideStockCount(log, a, command.CancelStockCount))))

	// ----- Stock movements ---------------------------------------------------
	mux.Handle("POST /api/v1/inventory/batches/{batchId}/corrections",
		stockManage(handleCorrectBatch(log, a)))
	mux.Handle("POST /api/v1/inventory/batches/{batchId}/block",
		stockBlock(handleBlockBatch(log, a, a.Commands.BlockBatch)))
	mux.Handle("POST /api/v1/inventory/batches/{batchId}/unblock",
		stockUnblock(handleBlockBatch(log, a, a.Commands.UnblockBatch)))
	mux.Handle("POST /api/v1/inventory/batches/{batchId}/movements",
		stockManage(handleLogStockMovement(log, a)))
	mux.Handle("POST /api/v1/inventory/movements/{movementId}/reversals", authn.RejectTenantScope(stockManage(handleReverseStockMovement(log, a))))
	mux.Handle("GET /api/v1/inventory/movements",
		stockRead(handleListMovementRegister(log, a)))
	mux.Handle("GET /api/v1/inventory/batches/{batchId}/movements",
		stockRead(handleListBatchMovements(log, a)))
	mux.Handle("GET /api/v1/inventory/products/{productId}/movements",
		stockRead(handleListProductMovements(log, a)))
}

// handleListProductMovements is GET /inventory/products/{productId}/movements (C-5): the ledger of a
// whole product across its batches, newest first, each row naming its batch.
func handleListProductMovements(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		productID, ok := parsePathUUID(w, r, "productId")
		if !ok {
			return
		}
		q := r.URL.Query()
		cursor, err := pagination.Decode(q.Get("cursor"), pagination.BindTenant(pagination.ListInventoryProductMoves, effTenant))
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidCursor, "invalid cursor")
			return
		}
		size, ok := httpanswer.PageSize(w, q.Get("page_size"))
		if !ok {
			return
		}
		page, err := a.Queries.ListProductMovementsPage.Handle(r.Context(), query.ListProductMovementsPageQuery{
			TenantID:  tenancy.ID(effTenant),
			ProductID: product.ID(productID.String()),
			Cursor:    cursor,
			PageSize:  size,
			Type:      batch.MovementType(strings.TrimSpace(q.Get("type"))),
		})
		switch {
		case errors.Is(err, product.ErrNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeProductNotFound, "product not found")
			return
		case errors.Is(err, stockmovement.ErrInvalid):
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, err.Error())
			return
		case err != nil:
			log.ErrorContext(r.Context(), "list product movements failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		items := make([]ProductMovementDto, 0, len(page.Items))
		for _, v := range page.Items {
			items = append(items, ProductMovementDto{MovementDto: movementViewToDto(v.MovementView), BatchNumber: v.BatchNumber})
		}
		httpanswer.WriteJSON(w, http.StatusOK, ListProductMovementsResponse{Items: items, HasMore: page.HasMore, NextCursor: page.NextCursor})
	})
}

// ----- Handlers --------------------------------------------------------------

func handleCreateProduct(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		var req CreateProductRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		if errs := productFieldErrors(req.ProductCategory, req.ReorderLevel, req.ExpiryAlertThresholdDays); errs != nil {
			httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed, errs)
			return
		}
		out, err := a.Commands.CreateProduct.Handle(r.Context(), command.CreateProductCommand{
			TenantID:                 tenancy.ID(effTenant),
			ActorMembershipID:        memberid.ID(c.MembershipID),
			SKU:                      req.SKU,
			Name:                     req.Name,
			DosageForm:               req.DosageForm,
			PackSize:                 req.PackSize,
			HSNCode:                  req.HSNCode,
			GSTRateID:                strings.TrimSpace(req.GSTRateID),
			Manufacturer:             req.Manufacturer,
			DefaultSaleRatePaise:     derefOr(req.DefaultSaleRatePaise, 0),
			GenericName:              derefOr(req.GenericName, ""),
			Composition:              derefOr(req.Composition, ""),
			StorageCondition:         derefOr(req.StorageCondition, ""),
			DrugSchedule:             strings.TrimSpace(derefOr(req.DrugSchedule, "")),
			DrugScheduleGiven:        req.DrugSchedule != nil,
			ProductCategory:          derefOr(req.ProductCategory, ""),
			ReorderLevel:             derefOr(req.ReorderLevel, 0),
			ExpiryAlertThresholdDays: req.ExpiryAlertThresholdDays,
			OwnBrand:                 req.OwnBrand,
		})
		var refusal *product.FieldRefusal
		switch {
		case errors.As(err, &refusal):
			httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed, refusal.Fields)
			return
		case errors.Is(err, product.ErrSKUTakenByInactive):
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeSKUTakenByInactive, "a deleted product used this SKU; pick another")
			return
		case errors.Is(err, product.ErrSKUTaken):
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeAlreadyExists, "sku already exists in this tenant")
			return
		case errors.Is(err, product.ErrInvalid):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed, err.Error())
			return
		case err != nil:
			log.ErrorContext(r.Context(), "create product failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, CreateProductResponse{ProductID: out.ProductID.String()})
	})
}

func handleGetProduct(log *slog.Logger, a app.Application) http.Handler {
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
		id, ok := parsePathUUID(w, r, "productId")
		if !ok {
			return
		}
		dto, err := readProductDto(r.Context(), a, tenancy.ID(effTenant), product.ID(id.String()))
		switch {
		case errors.Is(err, product.ErrNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeNotFound, "")
			return
		case err != nil:
			log.ErrorContext(r.Context(), "get product failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, dto)
	})
}

func handleUpdateProduct(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		id, ok := parsePathUUID(w, r, "productId")
		if !ok {
			return
		}
		var req UpdateProductRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		if errs := productFieldErrors(req.ProductCategory, req.ReorderLevel, req.ExpiryAlertThresholdDays); errs != nil {
			httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed, errs)
			return
		}
		err := a.Commands.UpdateProduct.Handle(r.Context(), command.UpdateProductCommand{
			TenantID:                 tenancy.ID(effTenant),
			ProductID:                product.ID(id.String()),
			ActorMembershipID:        memberid.ID(c.MembershipID),
			Name:                     req.Name,
			GSTRateID:                trimmed(req.GSTRateID),
			Manufacturer:             req.Manufacturer,
			DefaultSaleRatePaise:     req.DefaultSaleRatePaise,
			GenericName:              req.GenericName,
			Composition:              req.Composition,
			StorageCondition:         req.StorageCondition,
			DrugSchedule:             trimmed(req.DrugSchedule),
			ReorderLevel:             req.ReorderLevel,
			ExpiryAlertThresholdDays: req.ExpiryAlertThresholdDays,
			ProductCategory:          req.ProductCategory,
			DosageForm:               req.DosageForm,
			PackSize:                 req.PackSize,
			HSNCode:                  req.HSNCode,
			OwnBrand:                 req.OwnBrand,
		})
		writeProductResult(w, log, r, a, tenancy.ID(effTenant), product.ID(id.String()), "update product", err)
	})
}

// readProductDto is the single-product read shared by GET /inventory/products/{id} and
// every product write's answer (ADR 0074).
func readProductDto(ctx context.Context, a app.Application, tid tenancy.ID, id product.ID) (ProductDto, error) {
	v, err := a.Queries.GetProduct.Handle(ctx, query.GetProductQuery{TenantID: tid, ProductID: id})
	if err != nil {
		return ProductDto{}, err
	}
	return productViewToDto(v), nil
}

// writeProductResult answers a product write (ADR 0074): the product as GET
// /inventory/products/{id} returns it, to a caller who holds inventory.catalog.read;
// otherwise 204 once the write committed.
func writeProductResult(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenancy.ID, id product.ID, op string, err error) {
	httpanswer.Answer(w, r, httpanswer.Mutation[ProductDto]{
		Log: log, What: "read product after " + op, Status: http.StatusOK, Err: err,
		MapErr: func(w http.ResponseWriter, err error) {
			var refusal *product.FieldRefusal
			switch {
			case errors.As(err, &refusal):
				httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed, refusal.Fields)
			case completenesshttp.WriteAlreadySet(w, err, nil), completenesshttp.WriteNotSet(w, err, nil):
			case errors.Is(err, product.ErrNothingToCorrect):
				httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeNothingToCorrect, "")
			case errors.Is(err, product.ErrNotFound):
				httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeNotFound, "")
			case errors.Is(err, product.ErrInvalid):
				httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed, err.Error())
			default:
				log.ErrorContext(r.Context(), op+" failed", "err", err)
				httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			}
		},
		MayRead: func(ctx context.Context) bool {
			return authn.Satisfies(ctx, permission.IdentityPermissions.Inventory.Catalog.Read)
		},
		Read: func(ctx context.Context) (ProductDto, error) {
			return readProductDto(ctx, a, tid, id)
		},
		Hidden:    func(err error) bool { return errors.Is(err, product.ErrNotFound) },
		WriteJSON: httpanswer.WriteJSON,
	})
}

// handleChangeProductStatus serves POST .../deactivate (reactivate=false) and .../reactivate
// (reactivate=true). A product is never deleted (ADR 0073): both answer 200 with the updated
// product, and repeating either is a no-op that answers the same.
func handleChangeProductStatus(log *slog.Logger, a app.Application, reactivate bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		id, ok := parsePathUUID(w, r, "productId")
		if !ok {
			return
		}
		cmd := command.ChangeProductStatusCommand{
			TenantID:          tenancy.ID(effTenant),
			ProductID:         product.ID(id.String()),
			ActorMembershipID: memberid.ID(c.MembershipID),
		}
		var err error
		if reactivate {
			err = a.Commands.ReactivateProduct.Handle(r.Context(), cmd)
		} else {
			err = a.Commands.DeactivateProduct.Handle(r.Context(), cmd)
		}
		writeProductResult(w, log, r, a, cmd.TenantID, cmd.ProductID, "change product status", err)
	})
}

// handleListProductCategories serves the product form's category list: every
// category of the shared reference table. A category carries no GST rate; the
// rate is chosen from the company list (gst_rate_id).
func handleListProductCategories(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := authn.EffectiveTenantID(r.Context()); !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		size, ok := httpanswer.PageSize(w, r.URL.Query().Get("page_size"))
		if !ok {
			return
		}
		views, err := a.Queries.ListProductCategories.Handle(r.Context(), query.ListProductCategoriesQuery{})
		if err != nil {
			log.ErrorContext(r.Context(), "list product categories failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		page := pagination.FirstPage(views, size)
		items := make([]ProductCategoryDto, 0, len(page.Items))
		for _, v := range page.Items {
			items = append(items, ProductCategoryDto{Category: v.Category})
		}
		httpanswer.WriteJSON(w, http.StatusOK, ListProductCategoriesResponse{Items: items, HasMore: page.HasMore})
	})
}

func handleAddBatch(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		productID, ok := parsePathUUID(w, r, "productId")
		if !ok {
			return
		}
		var req AddBatchRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		if req.InitialQuantity != nil && *req.InitialQuantity < 0 {
			httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed,
				map[string][]string{"initial_quantity": {ruleTooSmall}})
			return
		}
		expiryDate, err := expiry.ParsePrintedMonth(req.ExpiryMonth)
		if err != nil {
			code := ruleInvalidFormat
			if strings.TrimSpace(req.ExpiryMonth) == "" {
				code = ruleRequired
			}
			httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed,
				map[string][]string{"expiry_month": {code}})
			return
		}
		out, err := a.Commands.AddBatch.Handle(r.Context(), command.AddBatchCommand{
			TenantID:                   tenancy.ID(effTenant),
			ProductID:                  product.ID(productID.String()),
			ActorMembershipID:          memberid.ID(c.MembershipID),
			BatchNumber:                req.BatchNumber,
			ManufactureDate:            req.ManufactureDate,
			ExpiryDate:                 expiryDate,
			ManufacturerName:           req.ManufacturerName,
			ManufacturingLicenceNumber: req.ManufacturingLicenceNumber,
			MRPPaise:                   req.MRPPaise,
			PurchasePricePaise:         req.PurchasePricePaise,
			InitialQuantity:            derefOr(req.InitialQuantity, 0),
		})
		switch {
		case errors.Is(err, product.ErrInactive):
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeProductInactive, "the product is inactive; reactivate it before adding a batch")
			return
		case errors.Is(err, product.ErrNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeNotFound, "product not found")
			return
		case errors.Is(err, batch.ErrBatchNumberTaken):
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeAlreadyExists, "batch_number already exists for this product")
			return
		case errors.Is(err, batch.ErrExpired):
			// Only reachable with initial_quantity: stock cannot be received
			// into a batch that is already expired. Nothing was written.
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeBatchExpired,
				"stock cannot be received into an expired batch; add the batch without initial_quantity")
			return
		case errors.Is(err, batch.ErrManufactureDateInFuture):
			httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed,
				map[string][]string{"manufacture_date": {ruleInFuture}})
			return
		case errors.Is(err, batch.ErrInvalid):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed, err.Error())
			return
		case err != nil:
			log.ErrorContext(r.Context(), "add batch failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, AddBatchResponse{BatchID: out.BatchID.String(), Warnings: nonNil(out.Warnings)})
	})
}

func handleListBatchesForProduct(log *slog.Logger, a app.Application) http.Handler {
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
		productID, ok := parsePathUUID(w, r, "productId")
		if !ok {
			return
		}
		q := r.URL.Query()
		cursor, err := pagination.Decode(q.Get("cursor"), pagination.BindTenant(pagination.ListInventoryProductBatches, effTenant))
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidCursor, "invalid cursor")
			return
		}
		size, ok := httpanswer.PageSize(w, q.Get("page_size"))
		if !ok {
			return
		}
		page, err := a.Queries.ListBatchesByProduct.Handle(r.Context(), query.ListBatchesByProductQuery{
			TenantID:       tenancy.ID(effTenant),
			ProductID:      product.ID(productID.String()),
			Cursor:         cursor,
			PageSize:       size,
			IncludeExpired: q.Get("include_expired") == "true",
		})
		if err != nil {
			log.ErrorContext(r.Context(), "list batches failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		items := make([]BatchDto, 0, len(page.Items))
		for _, v := range page.Items {
			items = append(items, batchViewToDto(r.Context(), v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, ListBatchesResponse{
			Items:      items,
			HasMore:    page.HasMore,
			NextCursor: page.NextCursor,
		})
	})
}

func handleGetBatch(log *slog.Logger, a app.Application) http.Handler {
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
		id, ok := parsePathUUID(w, r, "batchId")
		if !ok {
			return
		}
		v, err := a.Queries.GetBatch.Handle(r.Context(), query.GetBatchQuery{
			TenantID: tenancy.ID(effTenant),
			BatchID:  batch.ID(id.String()),
		})
		switch {
		case errors.Is(err, batch.ErrNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeNotFound, "")
			return
		case err != nil:
			log.ErrorContext(r.Context(), "get batch failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, batchViewToDto(r.Context(), v))
	})
}

// handleFillBatch is PATCH /inventory/batches/{batchId}: fills the printed fields an import left
// missing, fill-only (owner Ruling 19). It answers the batch as GET returns it to a caller who
// holds inventory.stock.read, else 204 (ADR 0074).
func handleFillBatch(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		c, signedIn := authn.ClaimsFromContext(r.Context())
		if !signedIn {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		id, ok := parsePathUUID(w, r, "batchId")
		if !ok {
			return
		}
		var req FillBatchRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		fill := batch.Fill{
			BatchNumber: req.BatchNumber,
			MRPPaise:    req.MRPPaise, PurchasePricePaise: req.PurchasePricePaise,
			ManufacturerName: req.ManufacturerName, ManufacturingLicenceNumber: req.ManufacturingLicenceNumber,
			ManufactureDate: req.ManufactureDate,
			PriceHidden:     !authn.Satisfies(r.Context(), permission.IdentityPermissions.Purchase.Bills.Read),
		}
		if req.Expiry != nil {
			exp, err := expiry.ParsePrintedMonth(*req.Expiry)
			if err != nil {
				httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed,
					map[string][]string{"expiry": {ruleInvalidFormat}})
				return
			}
			fill.ExpiryDate = &exp
		}
		tid, bid := tenancy.ID(effTenant), batch.ID(id.String())
		err := a.Commands.FillBatch.Handle(r.Context(), command.FillBatchCommand{
			TenantID: tid, ActorMembershipID: memberid.ID(c.MembershipID), BatchID: bid, Fill: fill,
		})
		httpanswer.Answer(w, r, httpanswer.Mutation[BatchDto]{
			Log: log, What: "read batch after fill", Status: http.StatusOK, Err: err,
			MapErr: func(w http.ResponseWriter, err error) {
				switch {
				case completenesshttp.WriteAlreadySet(w, err, batchFillMembers):
				case errors.Is(err, batch.ErrBatchNumberTaken):
					httpanswer.WriteFieldProblem(w, http.StatusConflict, ErrCodeAlreadyExists, "batch_number already exists for this product",
						map[string][]string{"batch_number": {ErrCodeAlreadyExists}})
				case errors.Is(err, batch.ErrManufactureDateInFuture):
					httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed,
						map[string][]string{"manufacture_date": {ruleInFuture}})
				case errors.Is(err, batch.ErrNotFound):
					httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeNotFound, "")
				case errors.Is(err, batch.ErrConcurrencyConflict):
					httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeConcurrencyConflict, "batch was modified concurrently; retry")
				case errors.Is(err, batch.ErrInvalid):
					httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed, err.Error())
				default:
					log.ErrorContext(r.Context(), "fill batch failed", "err", err)
					httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
				}
			},
			MayRead: func(ctx context.Context) bool {
				return authn.Satisfies(ctx, permission.IdentityPermissions.Inventory.Stock.Read)
			},
			Read: func(ctx context.Context) (BatchDto, error) {
				v, err := a.Queries.GetBatch.Handle(ctx, query.GetBatchQuery{TenantID: tid, BatchID: bid})
				if err != nil {
					return BatchDto{}, err
				}
				return batchViewToDto(ctx, v), nil
			},
			Hidden:    func(err error) bool { return errors.Is(err, batch.ErrNotFound) },
			WriteJSON: httpanswer.WriteJSON,
		})
	})
}

func handleLogStockMovement(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		batchID, ok := parsePathUUID(w, r, "batchId")
		if !ok {
			return
		}
		var req LogMovementRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		// Reservation and release are the order saga's bookkeeping, applied by
		// the order-event handlers; a person must not forge or drop an
		// order's hold here.
		if !isPublicMovementType(batch.MovementType(req.Type)) {
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeInvalidMovementType,
				"type must be one of inbound, outbound, adjustment, quarantine, release_quarantine, write_off")
			return
		}
		out, err := a.Commands.LogStockMovement.Handle(r.Context(), command.LogStockMovementCommand{
			TenantID:          tenancy.ID(effTenant),
			BatchID:           batch.ID(batchID.String()),
			ActorMembershipID: memberid.ID(c.MembershipID),
			Type:              batch.MovementType(req.Type),
			Direction:         batch.Direction(req.Direction),
			Quantity:          req.Quantity,
			Reason:            req.Reason,
			SourceReference:   req.SourceReference,
		})
		if code := directionCode(err); code != "" { // the value object's typed refusals (C-6, RG2-M13)
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, code, err.Error())
			return
		}
		if completenesshttp.WriteProblem(w, err) { // an outbound from a batch without an expiry
			return
		}
		switch {
		case errors.Is(err, stockchange.ErrApprovalRequired):
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeApprovalRequired, err.Error())
			return
		case errors.Is(err, batch.ErrNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeNotFound, "batch not found")
			return
		case errors.Is(err, batch.ErrInsufficientStock), errors.Is(err, batch.ErrInsufficientFree):
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeInsufficientStock, err.Error())
			return
		case errors.Is(err, batch.ErrInsufficientQuarantined):
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeInsufficientQuarantined, err.Error())
			return
		case errors.Is(err, batch.ErrExpired):
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeBatchExpired, err.Error())
			return
		case errors.Is(err, batch.ErrBlocked):
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeBatchBlocked, err.Error())
			return
		case errors.Is(err, batch.ErrConcurrencyConflict):
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeConcurrencyConflict,
				"batch was modified concurrently; retry")
			return
		case errors.Is(err, batch.ErrInvalid),
			errors.Is(err, stockmovement.ErrInvalid):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed, err.Error())
			return
		case err != nil:
			log.ErrorContext(r.Context(), "log stock movement failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, LogMovementResponse{
			MovementID:               out.MovementID.String(),
			QuantityOnHandAfter:      out.QuantityOnHandAfter,
			QuantityQuarantinedAfter: out.QuantityQuarantinedAfter,
		})
	})
}

func handleListBatchMovements(log *slog.Logger, a app.Application) http.Handler {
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
		batchID, ok := parsePathUUID(w, r, "batchId")
		if !ok {
			return
		}
		q := r.URL.Query()
		cursor, err := pagination.Decode(q.Get("cursor"), pagination.BindTenant(pagination.ListInventoryBatchMoves, effTenant))
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidCursor, "invalid cursor")
			return
		}
		var filterType batch.MovementType
		if t := strings.TrimSpace(q.Get("type")); t != "" {
			filterType = batch.MovementType(t)
		}
		size, ok := httpanswer.PageSize(w, q.Get("page_size"))
		if !ok {
			return
		}
		page, err := a.Queries.ListBatchMovementsPage.Handle(r.Context(), query.ListBatchMovementsPageQuery{
			TenantID: tenancy.ID(effTenant),
			BatchID:  batch.ID(batchID.String()),
			Cursor:   cursor,
			PageSize: size,
			Type:     filterType,
		})
		switch {
		case errors.Is(err, stockmovement.ErrInvalid):
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, err.Error())
			return
		case err != nil:
			log.ErrorContext(r.Context(), "list movements failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		items := make([]MovementDto, 0, len(page.Items))
		for _, v := range page.Items {
			items = append(items, movementViewToDto(v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, ListMovementsResponse{
			Items:      items,
			HasMore:    page.HasMore,
			NextCursor: page.NextCursor,
		})
	})
}

func handleFefoBatches(log *slog.Logger, a app.Application) http.Handler {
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
		productID, ok := parsePathUUID(w, r, "productId")
		if !ok {
			return
		}
		batches, err := a.Queries.FefoBatches.Handle(r.Context(), query.FefoBatchesQuery{
			TenantID:  tenancy.ID(effTenant),
			ProductID: product.ID(productID.String()),
		})
		if err != nil {
			log.ErrorContext(r.Context(), "fefo batches failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		items := make([]BatchDto, 0, len(batches))
		for _, b := range batches {
			items = append(items, batchViewToDto(r.Context(), b))
		}
		httpanswer.WriteJSON(w, http.StatusOK, FefoBatchesResponse{Items: items})
	})
}

func handlePickingList(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		orderID, ok := parsePathUUID(w, r, "orderId")
		if !ok {
			return
		}
		lines, err := a.Queries.PickingList.Handle(r.Context(), query.PickingListQuery{
			TenantID: tenancy.ID(effTenant),
			OrderID:  orderID.String(),
		})
		if err != nil {
			log.ErrorContext(r.Context(), "picking list failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		items := make([]PickingLineDto, 0, len(lines))
		for _, l := range lines {
			items = append(items, PickingLineDto{
				ProductName: l.ProductName, BatchNumber: l.BatchNumber, ExpiryDate: l.ExpiryDate, Quantity: l.Quantity,
			})
		}
		httpanswer.WriteJSON(w, http.StatusOK, PickingListResponse{Items: items})
	})
}

// ----- Helpers --------------------------------------------------------------

// parsePathUUID extracts + validates a UUID path value; writes 400 +
// returns (uuid.Nil, false) on bad input.
func parsePathUUID(w http.ResponseWriter, r *http.Request, name string) (uuid.UUID, bool) {
	raw := r.PathValue(name)
	canon, ok := authn.CanonicalID(raw)
	if ok {
		if id, err := uuid.Parse(canon); err == nil {
			return id, true
		}
	}
	httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidID,
		name+" path parameter must be a UUID")
	return uuid.Nil, false
}

// trimmed returns a pointer to the trimmed value, or nil when p is nil.
func trimmed(p *string) *string {
	if p == nil {
		return nil
	}
	v := strings.TrimSpace(*p)
	return &v
}

// textOrNil is an optional text member: null when the record has none ("").
func textOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// timeOrNil is an optional date member: null when the record has none (the zero time).
func timeOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// batchFillMembers is the wire member of each batch field a fill names, where they differ.
//
//nolint:gochecknoglobals // read-only lookup
var batchFillMembers = map[string]string{
	batch.FieldExpiryDate:    "expiry",
	batch.FieldMRP:           "mrp_paise",
	batch.FieldPurchasePrice: "purchase_price_paise",
}

// missingFilter reads ?missing=: "" (no filter), a product gap field or "batch." and a batch
// gap field; ok is false for anything else.
func missingFilter(v string) (string, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", true
	}
	if f, isBatch := strings.CutPrefix(v, "batch."); isBatch {
		return v, slices.Contains(batch.GapFields(), f)
	}
	return v, slices.Contains(product.GapFields(), v)
}

// derefOr returns *p, or fallback when the request did not send the field.
func derefOr[T comparable](p *T, fallback T) T {
	if p == nil {
		return fallback
	}
	return *p
}

// ----- Projections ----------------------------------------------------------

// productViewToDto maps the app-layer read View to the wire DTO (1:1).
// Per STRICT CQRS the write aggregate never reaches the port — the
// projection lives in query.projectProduct; this is a trivial copy.
func productViewToDto(v query.ProductView) ProductDto {
	return ProductDto{
		ID:            v.ID,
		TenantID:      v.TenantID,
		SKU:           v.SKU,
		Name:          v.Name,
		DosageForm:    textOrNil(v.DosageForm),
		PackSize:      textOrNil(v.PackSize),
		HSNCode:       textOrNil(v.HSNCode),
		GSTRateBps:    v.GSTRateBps,
		Manufacturer:  v.Manufacturer,
		IsActive:      v.IsActive,
		OwnBrand:      v.OwnBrand,
		MissingFields: completeness.GapsOf(completeness.KindProduct, v.MissingFields),
		Incomplete:    len(v.MissingFields) > 0,
		CreatedAt:     v.CreatedAt,
		UpdatedAt:     v.UpdatedAt,

		ProductCategory:          v.ProductCategory,
		ReorderLevel:             v.ReorderLevel,
		ExpiryAlertThresholdDays: v.ExpiryAlertThresholdDays,

		GSTRateID:            textOrNil(v.GSTRateID),
		GSTRateLabel:         v.GSTRateLabel,
		DefaultSaleRatePaise: v.DefaultSaleRatePaise,
		GenericName:          v.GenericName,
		Composition:          v.Composition,
		StorageCondition:     v.StorageCondition,
		DrugSchedule:         v.DrugScheduleClassID,
		DrugScheduleLabel:    v.DrugScheduleLabel,

		StockOnHand:      v.StockOnHand,
		StockReserved:    v.StockReserved,
		StockAvailable:   v.StockAvailable,
		StockUnsellable:  v.StockUnsellable,
		StockQuarantined: v.StockQuarantined,
		EarliestExpiry:   v.EarliestExpiry,
	}
}

// batchViewToDto maps the app-layer read View to the wire DTO, the one place a batch leaves the API:
// what the company paid is left out unless the caller on ctx reads purchase bills.
func batchViewToDto(ctx context.Context, v query.BatchView) BatchDto {
	if !authn.Satisfies(ctx, permission.IdentityPermissions.Purchase.Bills.Read) {
		v.PurchasePricePaise = nil
	}
	var month, lastDay *string
	if !v.ExpiryDate.IsZero() {
		m := expiry.PrintedMonth(v.ExpiryDate)
		month = &m
	}
	if !v.LastSellableDay.IsZero() {
		d := v.LastSellableDay.Format(time.DateOnly)
		lastDay = &d
	}
	return BatchDto{
		ID:                         v.ID,
		ProductID:                  v.ProductID,
		TenantID:                   v.TenantID,
		BatchNumber:                textOrNil(v.BatchNumber),
		ManufactureDate:            timeOrNil(v.ManufactureDate),
		ExpiryMonth:                month,
		ExpiryDate:                 timeOrNil(v.ExpiryDate),
		ManufacturerName:           textOrNil(v.ManufacturerName),
		ManufacturingLicenceNumber: textOrNil(v.ManufacturingLicenceNumber),
		MRPPaise:                   v.MRPPaise,
		PurchasePricePaise:         v.PurchasePricePaise,
		SupplierID:                 textOrNil(v.SupplierID),
		SourceKey:                  textOrNil(v.SourceKey),
		OpeningStockPending:        textOrNil(v.OpeningStockPending),
		MissingFields:              completeness.GapsOf(completeness.KindBatch, v.MissingFields),
		Incomplete:                 len(v.MissingFields) > 0,
		QuantityOnHand:             v.QuantityOnHand,
		QuantityReserved:           v.QuantityReserved,
		QuantityQuarantined:        v.QuantityQuarantined,
		QuantityAvailable:          v.QuantityAvailable,
		QuantityUnsellable:         v.QuantityUnsellable,
		Sellable:                   v.Sellable,
		LastSellableDay:            lastDay,
		PastPrintedExpiry:          v.PastPrintedExpiry,
		Version:                    v.Version,
		CreatedAt:                  v.CreatedAt,
		UpdatedAt:                  v.UpdatedAt,
		Committed:                  v.Committed,
		Blocked:                    v.Blocked,
		BlockReason:                textOrNil(v.BlockReason),
	}
}

// directionCode maps the direction value object's refusals (batch.Direction.CheckFor) to their wire
// codes; "" for any other error.
func directionCode(err error) string {
	switch {
	case errors.Is(err, batch.ErrDirectionRequired):
		return ErrCodeDirectionRequired
	case errors.Is(err, batch.ErrDirectionInvalid):
		return ErrCodeInvalidDirection
	case errors.Is(err, batch.ErrDirectionNotAllowed):
		return ErrCodeDirectionNotAllowed
	}
	return ""
}

// movementDirection is the way an adjustment row moved the batch (batch.DirectionOfLedger); absent for
// every other type.
func movementDirection(v query.MovementView) string {
	return string(batch.DirectionOfLedger(batch.MovementType(v.Type), v.Quantity))
}

// movementViewToDto maps the app-layer read View to the wire DTO (1:1).
func movementViewToDto(v query.MovementView) MovementDto {
	return MovementDto{
		Reversible: v.Reversible, ReversesMovementID: v.ReversesMovementID,
		Direction:           movementDirection(v),
		ID:                  v.ID,
		BatchID:             v.BatchID,
		ProductID:           v.ProductID,
		TenantID:            v.TenantID,
		Type:                v.Type,
		Quantity:            v.Quantity,
		QuantityOnHandAfter: v.QuantityOnHandAfter,
		Reason:              v.Reason,
		ActorMembershipID:   v.ActorMembershipID,
		OperatorPersonID:    v.OperatorPersonID,
		// *string round-trip preserves absent-vs-empty distinction per
		// ADR 0061 amendment 1 (M3) — View stores *string.
		SourceReference: v.SourceReference,
		OccurredAt:      v.OccurredAt,
	}
}

// nonNil returns a non-nil slice so a JSON list is [] and never null.
func nonNil(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

// isPublicMovementType reports whether t may be logged through the public
// movement route: the manual types (stock in or out, a count correction, and the
// quarantine trio), never the saga-owned reservation and release.
func isPublicMovementType(t batch.MovementType) bool {
	switch t {
	case batch.MovementInbound, batch.MovementOutbound, batch.MovementAdjustment,
		batch.MovementQuarantine, batch.MovementReleaseQuarantine, batch.MovementWriteOff:
		return true
	default:
		return false
	}
}
