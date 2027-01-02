package ports

import (
	"context"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
)

// orderRoutes registers the purchase orders:
//
//	POST  /api/v1/purchase/orders                          raise a draft
//	GET   /api/v1/purchase/orders                          list (keyset; ?view=open|awaiting|<state>&supplier_id=)
//	GET   /api/v1/purchase/orders/{orderId}                read, with its receipts
//	PATCH /api/v1/purchase/orders/{orderId}                edit a draft
//	POST  /api/v1/purchase/orders/{orderId}/placements     send it (no approval step)
//	POST  /api/v1/purchase/orders/{orderId}/cancel         withdraw before any receipt
//	POST  /api/v1/purchase/orders/{orderId}/short-closures end an order that will not be filled in full
func (s server) orderRoutes(mux *http.ServeMux, verifier authn.Verifier, validator authn.StampValidator) {
	p := permission.IdentityPermissions.Purchase.Orders
	read := authn.RequirePermission(verifier, validator, p.Read)
	manage := authn.RequirePermission(verifier, validator, p.Manage)
	mux.Handle("POST /api/v1/purchase/orders", manage(http.HandlerFunc(s.createOrder)))
	mux.Handle("GET /api/v1/purchase/orders", read(http.HandlerFunc(s.listOrders)))
	mux.Handle("GET /api/v1/purchase/orders/{orderId}", read(http.HandlerFunc(s.getOrder)))
	mux.Handle("PATCH /api/v1/purchase/orders/{orderId}", manage(http.HandlerFunc(s.editOrder)))
	mux.Handle("POST /api/v1/purchase/orders/{orderId}/placements", manage(s.changeOrder(command.POPlace)))
	mux.Handle("POST /api/v1/purchase/orders/{orderId}/cancel", manage(s.changeOrder(command.POCancel)))
	mux.Handle("POST /api/v1/purchase/orders/{orderId}/short-closures", manage(s.changeOrder(command.POShortClose)))
}

// poHeader turns the request into the command's header, answering 400 for a malformed date and 422 for a
// malformed id ([bodyID]).
func poHeader(w http.ResponseWriter, req PurchaseOrderRequest) (command.POHeader, bool) {
	expected, ok := dateField(w, "expected_on", req.ExpectedOn)
	if !ok {
		return command.POHeader{}, false
	}
	supplierID, ok := bodyID(w, "supplier_id", req.SupplierID)
	if !ok {
		return command.POHeader{}, false
	}
	h := command.POHeader{SupplierID: supplierID, Notes: req.Notes}
	if !expected.IsZero() {
		h.ExpectedOn = &expected
	}
	for i, l := range req.Lines {
		itemID, ok := bodyID(w, lineField(i, "item_id"), l.ItemID)
		if !ok {
			return command.POHeader{}, false
		}
		h.Lines = append(h.Lines, command.POLine{Kind: purchaseorder.LineKind(l.Kind), ItemID: itemID, OrderedQty: l.OrderedQty, FreeQty: l.FreeQty, RatePaise: l.RatePaise})
	}
	return h, true
}

func (s server) readOrder(ctx context.Context, tid tenancy.ID, id string) (PurchaseOrderDto, error) {
	v, err := s.a.Queries.GetOrder.Handle(ctx, query.GetOrderQuery{TenantID: tid, OrderID: purchaseorder.ID(id)})
	if err != nil {
		return PurchaseOrderDto{}, err
	}
	return orderDto(v), nil
}

func (s server) createOrder(w http.ResponseWriter, r *http.Request) {
	actor, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	var req PurchaseOrderRequest
	if !decode(w, r, &req) {
		return
	}
	header, ok := poHeader(w, req)
	if !ok {
		return
	}
	out, err := s.a.Commands.CreatePurchaseOrder.Handle(r.Context(), command.CreatePurchaseOrderCommand{TenantID: tid, Actor: actor, POHeader: header})
	if err != nil {
		s.fail(w, r, err, "create purchase order")
		return
	}
	created(w, out.OrderID.String(), out.Number, nil)
}

func (s server) getOrder(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "orderId")
	if !ok {
		return
	}
	dto, err := s.readOrder(r.Context(), tid, id)
	if err != nil {
		s.fail(w, r, err, "get purchase order")
		return
	}
	writeOK(w, dto)
}

func (s server) editOrder(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "orderId")
	if !ok {
		return
	}
	var req PurchaseOrderEditRequest
	if !decode(w, r, &req) {
		return
	}
	if req.ExpectedVersion == nil {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "expected_version is required")
		return
	}
	header, ok := poHeader(w, req.PurchaseOrderRequest)
	if !ok {
		return
	}
	_, err := s.a.Commands.ChangePurchaseOrder.Handle(r.Context(), command.ChangePurchaseOrderCommand{TenantID: tid, OrderID: purchaseorder.ID(id), Change: command.POEdit, Edit: header, ExpectedVersion: *req.ExpectedVersion})
	answerWrite(w, r, s, permission.IdentityPermissions.Purchase.Orders.Read, "edit purchase order", err, func(ctx context.Context) (PurchaseOrderDto, error) {
		return s.readOrder(ctx, tid, id)
	})
}

func (s server) changeOrder(change command.POChange) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		id, ok := pathID(w, r, "orderId")
		if !ok {
			return
		}
		var reason string
		if change != command.POPlace {
			var req ReasonRequest
			if !decode(w, r, &req) {
				return
			}
			reason = req.Reason
		}
		_, err := s.a.Commands.ChangePurchaseOrder.Handle(r.Context(), command.ChangePurchaseOrderCommand{TenantID: tid, OrderID: purchaseorder.ID(id), Change: change, Reason: reason})
		answerWrite(w, r, s, permission.IdentityPermissions.Purchase.Orders.Read, string(change)+" purchase order", err, func(ctx context.Context) (PurchaseOrderDto, error) {
			return s.readOrder(ctx, tid, id)
		})
	}
}

func (s server) listOrders(w http.ResponseWriter, r *http.Request) {
	q, ok := s.purchaseOrdersListRequest(w, r)
	if !ok {
		return
	}
	page, err := s.a.Queries.ListOrders.Handle(r.Context(), q)
	if err != nil {
		s.fail(w, r, err, "list purchase orders")
		return
	}
	writeOK(w, listOf(page, orderRowDto))
}

// purchaseOrdersListRequest reads the list's filters and page; the list and its export share it.
func (s server) purchaseOrdersListRequest(w http.ResponseWriter, r *http.Request) (query.ListOrdersQuery, bool) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return query.ListOrdersQuery{}, false
	}
	supplierID, ok := optionalID(w, r, "supplier_id")
	if !ok {
		return query.ListOrdersQuery{}, false
	}
	dates, ok := dateRange(w, r, "date")
	if !ok {
		return query.ListOrdersQuery{}, false
	}
	filter := query.OrderFilter{View: r.URL.Query().Get("view"), Supplier: supplierID, Dates: dates}
	states, _ := filter.States() // an unknown view is refused by the handler
	p, ok := searchPageQuery(w, r, func(q string) pagination.Binding {
		return query.OrdersFiltered(pagination.BindTenant(pagination.ListPurchaseOrders, tid), states, filter, q)
	})
	if !ok {
		return query.ListOrdersQuery{}, false
	}
	return query.ListOrdersQuery{TenantID: tid, Page: p, Filter: filter}, true
}
