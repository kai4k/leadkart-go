package ports

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/parcel"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// ----- actor / tenant / id extraction ---------------------------------------

// actorTenant resolves the caller's membership + tenant, writing the
// appropriate error + returning ok=false on failure. Returns membership.ID
// (not the JWT claims struct) so this port does not import identity/app/jwt
// (TestArch_NoCrossModuleImports).
func actorTenant(w http.ResponseWriter, r *http.Request) (membership.ID, tenant.ID, bool) {
	c, ok := authn.ClaimsFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
		return "", "", false
	}
	effTenant, ok := authn.EffectiveTenantID(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
		return "", "", false
	}
	tid := tenant.ID(effTenant)
	return membership.ID(c.MembershipID), tid, true
}

func actorTenantQuotation(w http.ResponseWriter, r *http.Request) (membership.ID, tenant.ID, quotation.ID, bool) {
	actor, tid, ok := actorTenant(w, r)
	if !ok {
		return "", "", "", false
	}
	id, ok := parseQuotationID(w, r)
	if !ok {
		return "", "", "", false
	}
	return actor, tid, id, true
}

func actorTenantOrder(w http.ResponseWriter, r *http.Request) (membership.ID, tenant.ID, order.ID, bool) {
	actor, tid, ok := actorTenant(w, r)
	if !ok {
		return "", "", "", false
	}
	id, ok := parseOrderID(w, r)
	if !ok {
		return "", "", "", false
	}
	return actor, tid, id, true
}

func parseQuotationID(w http.ResponseWriter, r *http.Request) (quotation.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("quotationId"))
	if !ok {
		writeError(w, http.StatusBadRequest, errCodeInvalidQuotationID, "quotationId must be a UUID")
		return "", false
	}
	return quotation.ID(id), true
}

func parseOrderID(w http.ResponseWriter, r *http.Request) (order.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("orderId"))
	if !ok {
		writeError(w, http.StatusBadRequest, errCodeInvalidOrderID, "orderId must be a UUID")
		return "", false
	}
	return order.ID(id), true
}

// decode reads a JSON body, writing a 400 + returning false on malformed input.
func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
		return false
	}
	return true
}

func derefTime(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

// ----- error mapping --------------------------------------------------------

// writeQuotationResult answers a quotation write: on success 200 with the
// quotation as GET /orders/quotations/{id} returns it (same query, same
// projection; the response IS the refetch, ADR 0038 web contract); otherwise
// the mapped refusal.
func writeQuotationResult(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenant.ID, id quotation.ID, err error, op string) {
	if err != nil {
		mapQuotationMutation(w, log, r, err, op)
		return
	}
	v, err := a.Queries.GetQuotation.Handle(r.Context(), query.GetQuotationQuery{TenantID: tid, QuotationID: id})
	switch {
	case errors.Is(err, query.ErrQuotationNotFound):
		writeError(w, http.StatusNotFound, errCodeQuotationNotFound, "")
	case err != nil:
		internal(w, log, r, "read quotation after "+op, err)
	default:
		writeJSON(w, http.StatusOK, quotationToDto(*v))
	}
}

// writeOrderResult is [writeQuotationResult] for an order (GET /orders/orders/{id}).
func writeOrderResult(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenant.ID, id order.ID, err error, op string) {
	if err != nil {
		mapOrderMutation(w, log, r, err, op)
		return
	}
	v, err := a.Queries.GetOrder.Handle(r.Context(), query.GetOrderQuery{TenantID: tid, OrderID: id})
	switch {
	case errors.Is(err, query.ErrOrderNotFound):
		writeError(w, http.StatusNotFound, errCodeOrderNotFound, "")
	case err != nil:
		internal(w, log, r, "read order after "+op, err)
	default:
		writeJSON(w, http.StatusOK, orderToDto(*v))
	}
}

// mapQuotationMutation maps a failed quotation write (err is never nil).
func mapQuotationMutation(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error, op string) {
	switch {
	case errors.Is(err, quotation.ErrNotFound):
		writeError(w, http.StatusNotFound, errCodeQuotationNotFound, "")
	case errors.Is(err, quotation.ErrInvalidTransition):
		writeError(w, http.StatusConflict, errCodeInvalidTransition, err.Error())
	case errors.Is(err, textlimit.ErrInvalid):
		te, _ := textlimit.Of(err)
		writeError(w, http.StatusUnprocessableEntity, te.Code(), te.Error())
	case errors.Is(err, quotation.ErrInvalid):
		writeError(w, http.StatusUnprocessableEntity, errCodeValidation, err.Error())
	default:
		internal(w, log, r, op, err)
	}
}

// mapOrderMutation maps a failed order write (err is never nil).
func mapOrderMutation(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error, op string) {
	switch {
	case errors.Is(err, order.ErrNotFound):
		writeError(w, http.StatusNotFound, errCodeOrderNotFound, "")
	case errors.Is(err, order.ErrTokenAlreadyRecorded):
		writeError(w, http.StatusConflict, errCodeTokenAlreadyPaid, "the token payment for this order was already recorded")
	case errors.Is(err, order.ErrStockExpired):
		writeError(w, http.StatusConflict, errCodeStockExpired, "the order holds stock past its printed expiry; cancel the order, or return the expired batch to the maker, instead of packing it")
	case errors.Is(err, order.ErrInvalidTransition):
		writeError(w, http.StatusConflict, errCodeInvalidTransition, err.Error())
	case errors.Is(err, payment.ErrAlreadyExistsForExternalReference):
		writeError(w, http.StatusConflict, errCodePaymentConflict, "")
	case errors.Is(err, textlimit.ErrInvalid):
		te, _ := textlimit.Of(err)
		writeError(w, http.StatusUnprocessableEntity, te.Code(), te.Error())
	case errors.Is(err, parcel.ErrInvalid):
		var pe *parcel.Error
		errors.As(err, &pe)
		writeError(w, http.StatusUnprocessableEntity, pe.Code, pe.Detail)
	case errors.Is(err, order.ErrInvalid), errors.Is(err, payment.ErrInvalid):
		writeError(w, http.StatusUnprocessableEntity, errCodeValidation, err.Error())
	default:
		internal(w, log, r, op, err)
	}
}

func internal(w http.ResponseWriter, log *slog.Logger, r *http.Request, op string, err error) {
	log.ErrorContext(r.Context(), "orders: "+op, "err", err)
	writeError(w, http.StatusInternalServerError, errCodeInternalError, "")
}

// ----- request/response mapping ---------------------------------------------

// canonicalBodyID returns the canonical form of a body id, or answers 400 and
// reports false. An absent id passes through: a required id is the domain's
// 422 to give, not a malformed id.
func canonicalBodyID(w http.ResponseWriter, field, raw string) (string, bool) {
	if raw == "" {
		return "", true
	}
	id, ok := authn.CanonicalID(raw)
	if !ok {
		writeError(w, http.StatusBadRequest, errCodeInvalidBody, field+" must be a UUID")
		return "", false
	}
	return id, true
}

// toCmdItems maps line items, with every product_id in canonical form; a
// malformed one is answered 400 and reported as !ok.
func toCmdItems(w http.ResponseWriter, in []LineItemDto) ([]command.CreateQuotationLineItem, bool) {
	out := make([]command.CreateQuotationLineItem, len(in))
	for i, li := range in {
		product, ok := canonicalBodyID(w, "items[].product_id", li.ProductID)
		if !ok {
			return nil, false
		}
		out[i] = command.CreateQuotationLineItem{
			ProductID: product, SKU: li.SKU, Description: li.Description,
			Quantity: li.Quantity, UnitMrpPaise: li.UnitMrpPaise,
			UnitSalePaise: li.UnitSalePaise, GstRateBps: li.GstRateBps,
		}
	}
	return out, true
}

func viewItemsToDto(in []query.LineItemView) []LineItemDto {
	out := make([]LineItemDto, len(in))
	for i, li := range in {
		out[i] = LineItemDto{
			ProductID: li.ProductID, SKU: li.SKU, Description: li.Description,
			Quantity: li.Quantity, UnitMrpPaise: li.UnitMrpPaise,
			UnitSalePaise: li.UnitSalePaise, GstRateBps: li.GstRateBps,
		}
	}
	return out
}

func quotationToDto(v query.QuotationView) QuotationDto {
	return QuotationDto{
		ID: v.ID, TenantID: v.TenantID, CustomerLeadID: v.CustomerLeadID, State: v.State,
		RevisionNumber: v.RevisionNumber, Items: viewItemsToDto(v.Items),
		RejectionReason: v.RejectionReason, CreatedAt: v.CreatedAt,
	}
}

func orderToDto(v query.OrderView) OrderDto {
	return OrderDto{
		ID: v.ID, TenantID: v.TenantID, ApprovedQuotationID: v.ApprovedQuotationID,
		CustomerLeadID: v.CustomerLeadID, State: v.State, Items: viewItemsToDto(v.Items),
		SubtotalPaise: v.SubtotalPaise, TaxPaise: v.TaxPaise, GrandTotalPaise: v.GrandTotalPaise,
		InvoiceID: v.InvoiceID, ConsignmentNoteID: v.ConsignmentNoteID,
		ConfirmedAt: v.ConfirmedAt, PackedAt: v.PackedAt, InvoicedAt: v.InvoicedAt,
		DispatchedAt: v.DispatchedAt, DeliveredAt: v.DeliveredAt, CompletedAt: v.CompletedAt,
		CancelledAt: v.CancelledAt, CancellationReason: v.CancellationReason, CreatedAt: v.CreatedAt,
	}
}

func invoiceToDto(v query.InvoiceView) InvoiceDto {
	return InvoiceDto{
		ID: v.ID, OrderID: v.OrderID, NumberDisplay: v.NumberDisplay, Items: viewItemsToDto(v.Items),
		SubtotalPaise: v.SubtotalPaise, TaxPaise: v.TaxPaise, GrandTotalPaise: v.GrandTotalPaise, IssuedAt: v.IssuedAt,
	}
}

func paymentToDto(v query.PaymentView) PaymentDto {
	return PaymentDto{
		ID: v.ID, OrderID: v.OrderID, Kind: v.Kind, Method: v.Method,
		AmountPaise: v.AmountPaise, ExternalReference: v.ExternalReference, ReceivedAt: v.ReceivedAt,
	}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorResponse{
		Type:    "https://leadkart.api/errors/" + code,
		Title:   http.StatusText(status),
		Status:  status,
		Detail:  message,
		Error:   code,
		Message: message,
	})
}
