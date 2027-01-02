package ports

import (
	"context"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
)

// receiptRoutes registers goods in:
//
//	POST /api/v1/purchase/goods-receipts                 post a receipt (purchase.receipts.manage; without an order also purchase.receipts.direct)
//	GET  /api/v1/purchase/goods-receipts                 list (keyset; ?to_bill=true&supplier_id=)
//	GET  /api/v1/purchase/goods-receipts/{receiptId}     read, with the bills that cover it
//	POST /api/v1/purchase/goods-receipts/{receiptId}/abandonments         stop waiting for Inventory
//	POST /api/v1/purchase/goods-receipts/{receiptId}/cancellations        cancel a received receipt
//	POST /api/v1/purchase/goods-receipts/{receiptId}/cancellations/retry  re-send a late cancellation
func (s server) receiptRoutes(mux *http.ServeMux, verifier authn.Verifier, validator authn.StampValidator) {
	pu := permission.IdentityPermissions.Purchase
	read := authn.RequirePermission(verifier, validator, pu.Orders.Read)
	manage := authn.RequirePermission(verifier, validator, pu.Receipts.Manage)
	mux.Handle("POST /api/v1/purchase/goods-receipts", manage(http.HandlerFunc(s.postReceipt)))
	mux.Handle("GET /api/v1/purchase/goods-receipts", read(http.HandlerFunc(s.listReceipts)))
	mux.Handle("GET /api/v1/purchase/goods-receipts/{receiptId}", read(http.HandlerFunc(s.getReceipt)))
	mux.Handle("POST /api/v1/purchase/goods-receipts/{receiptId}/retry", manage(http.HandlerFunc(s.retryReceipt)))
	mux.Handle("POST /api/v1/purchase/goods-receipts/{receiptId}/abandonments", manage(http.HandlerFunc(s.abandonReceipt)))
	mux.Handle("POST /api/v1/purchase/goods-receipts/{receiptId}/cancellations", manage(http.HandlerFunc(s.cancelReceipt)))
	mux.Handle("POST /api/v1/purchase/goods-receipts/{receiptId}/cancellations/retry", manage(http.HandlerFunc(s.retryReceiptCancel)))
}

func (s server) readReceipt(ctx context.Context, tid tenancy.ID, id string) (GoodsReceiptDto, error) {
	v, err := s.a.Queries.GetReceipt.Handle(ctx, query.GetReceiptQuery{TenantID: tid, ReceiptID: goodsreceipt.ID(id)})
	if err != nil {
		return GoodsReceiptDto{}, err
	}
	return receiptDto(v, s.a.Now()), nil
}

// receiptLines turns the request lines into the command's, answering 400 for a malformed date and 422 for a
// malformed item id ([bodyID]).
func receiptLines(w http.ResponseWriter, in []ReceiptLineRequest) ([]command.ReceiptLine, bool) {
	out := make([]command.ReceiptLine, 0, len(in))
	for i, l := range in {
		mfg, ok := dateField(w, "mfg_date", l.MfgDate)
		if !ok {
			return nil, false
		}
		exp, ok := dateField(w, "expiry_date", l.ExpiryDate)
		if !ok {
			return nil, false
		}
		itemID, ok := bodyID(w, lineField(i, "item_id"), l.ItemID)
		if !ok {
			return nil, false
		}
		out = append(out, command.ReceiptLine{Kind: goodsreceipt.LineKind(l.Kind), ItemID: itemID, POLineNo: l.POLineNo, BatchNumber: l.BatchNumber,
			MfgDate: mfg, ExpiryDate: exp, MRPPaise: l.MRPPaise, RatePaise: l.RatePaise, ReceivedQty: l.ReceivedQty, FreeQty: l.FreeQty, RejectedQty: l.RejectedQty,
			ManufacturerName: l.ManufacturerName, ManufacturingLicenceNumber: l.ManufacturingLicenceNumber})
	}
	return out, true
}

func (s server) postReceipt(w http.ResponseWriter, r *http.Request) {
	actor, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	var req GoodsReceiptRequest
	if !decode(w, r, &req) {
		return
	}
	// a receipt without an order is the PO-less permission's (owner decision 2026-11-30)
	if req.PurchaseOrderID == "" && !hasPermission(r, permission.IdentityPermissions.Purchase.Receipts.Direct) {
		httpanswer.WriteProblem(w, http.StatusForbidden, errCodeDirectNotAllowed, "a receipt without a purchase order needs the purchase.receipts.direct permission")
		return
	}
	receivedOn, ok := dateField(w, "received_on", req.ReceivedOn)
	if !ok || !s.notAfterToday(w, "received_on", receivedOn) {
		return
	}
	supplierID, ok := bodyID(w, "supplier_id", req.SupplierID)
	if !ok {
		return
	}
	orderID, ok := optionalBodyID(w, "purchase_order_id", req.PurchaseOrderID)
	if !ok {
		return
	}
	lines, ok := receiptLines(w, req.Lines)
	if !ok {
		return
	}
	out, err := s.a.Commands.PostGoodsReceipt.Handle(r.Context(), command.PostGoodsReceiptCommand{TenantID: tid, Actor: actor, SupplierID: supplierID,
		PurchaseOrderID: orderID, SupplierRef: req.SupplierRef, ReceivedOn: receivedOn, Notes: req.Notes, Lines: lines})
	if err != nil {
		s.fail(w, r, err, "post goods receipt")
		return
	}
	createdWith(w, out.ReceiptID.String(), out.Number, string(out.Status), out.Warnings)
}

func (s server) getReceipt(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "receiptId")
	if !ok {
		return
	}
	dto, err := s.readReceipt(r.Context(), tid, id)
	if err != nil {
		s.fail(w, r, err, "get goods receipt")
		return
	}
	writeOK(w, dto)
}

func (s server) listReceipts(w http.ResponseWriter, r *http.Request) {
	q, ok := s.goodsReceiptsListRequest(w, r)
	if !ok {
		return
	}
	page, err := s.a.Queries.ListReceipts.Handle(r.Context(), q)
	if err != nil {
		s.fail(w, r, err, "list goods receipts")
		return
	}
	writeOK(w, listOf(page, receiptRowDto(s.a.Now())))
}

// goodsReceiptsListRequest reads the list's filters and page; the list and its export share it.
func (s server) goodsReceiptsListRequest(w http.ResponseWriter, r *http.Request) (query.ListReceiptsQuery, bool) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return query.ListReceiptsQuery{}, false
	}
	supplierID, ok := optionalID(w, r, "supplier_id")
	if !ok {
		return query.ListReceiptsQuery{}, false
	}
	dates, ok := dateRange(w, r, "date")
	if !ok {
		return query.ListReceiptsQuery{}, false
	}
	filter := query.ReceiptFilter{ToBill: r.URL.Query().Get("to_bill") == "true", Supplier: supplierID, Status: r.URL.Query().Get("status"), Dates: dates}
	p, ok := searchPageQuery(w, r, func(q string) pagination.Binding {
		return filter.Filtered(pagination.BindTenant(pagination.ListPurchaseReceipts, tid), q)
	})
	if !ok {
		return query.ListReceiptsQuery{}, false
	}
	return query.ListReceiptsQuery{TenantID: tid, Page: p, Filter: filter}, true
}

// retryReceipt is "Try again" of a pending receipt whose answer is late: the request goes to Inventory again, as it
// was and under the same id, so the stock moves once. A receipt that is no longer pending answers 409 not_pending.
func (s server) retryReceipt(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "receiptId")
	if !ok {
		return
	}
	err := s.a.Commands.ResendStockRequest.Handle(r.Context(), command.ResendStockRequestCommand{TenantID: tid, Receipt: goodsreceipt.ID(id)})
	answerWrite(w, r, s, permission.IdentityPermissions.Purchase.Orders.Read, "retry goods receipt", err, func(ctx context.Context) (GoodsReceiptDto, error) {
		return s.readReceipt(ctx, tid, id)
	})
}

// abandonReceipt stops waiting for Inventory's answer to a pending or cancelling receipt: Inventory refuses the
// request unless it already decided it, and the receipt shows the answer once it arrives.
func (s server) abandonReceipt(w http.ResponseWriter, r *http.Request) {
	actor, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "receiptId")
	if !ok {
		return
	}
	err := s.a.Commands.AbandonStockRequest.Handle(r.Context(), command.AbandonStockRequestCommand{TenantID: tid, Receipt: goodsreceipt.ID(id), Actor: actor})
	answerWrite(w, r, s, permission.IdentityPermissions.Purchase.Orders.Read, "abandon goods receipt", err, func(ctx context.Context) (GoodsReceiptDto, error) {
		return s.readReceipt(ctx, tid, id)
	})
}

// cancelReceipt starts cancelling a received receipt; the answer shows it cancelling, or cancelled when it
// brought nothing in.
func (s server) cancelReceipt(w http.ResponseWriter, r *http.Request) {
	actor, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "receiptId")
	if !ok {
		return
	}
	var req ReasonRequest
	if !decode(w, r, &req) {
		return
	}
	err := s.a.Commands.CancelGoodsReceipt.Handle(r.Context(), command.CancelGoodsReceiptCommand{TenantID: tid, Receipt: goodsreceipt.ID(id), Reason: req.Reason, Actor: actor})
	answerWrite(w, r, s, permission.IdentityPermissions.Purchase.Orders.Read, "cancel goods receipt", err, func(ctx context.Context) (GoodsReceiptDto, error) {
		return s.readReceipt(ctx, tid, id)
	})
}

// retryReceiptCancel is "Try again" of a cancellation whose step is late.
func (s server) retryReceiptCancel(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "receiptId")
	if !ok {
		return
	}
	err := s.a.Commands.ResendReceiptCancel.Handle(r.Context(), command.ResendReceiptCancelCommand{TenantID: tid, Receipt: goodsreceipt.ID(id)})
	answerWrite(w, r, s, permission.IdentityPermissions.Purchase.Orders.Read, "retry goods receipt cancel", err, func(ctx context.Context) (GoodsReceiptDto, error) {
		return s.readReceipt(ctx, tid, id)
	})
}
