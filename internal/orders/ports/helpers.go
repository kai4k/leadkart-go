package ports

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/parcel"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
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
		httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
		return "", "", false
	}
	effTenant, ok := authn.EffectiveTenantID(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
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
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidQuotationID, "quotationId must be a UUID")
		return "", false
	}
	return quotation.ID(id), true
}

func parseOrderID(w http.ResponseWriter, r *http.Request) (order.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("orderId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidOrderID, "orderId must be a UUID")
		return "", false
	}
	return order.ID(id), true
}

// decode reads a JSON body, writing a 400 + returning false on malformed input.
func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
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

// orderScope / quotationScope resolve the caller's lead scope for the two
// resources (ADR 0075): orders.orders.read_all or read_team widen it, else it is
// the leads assigned to the caller.
func orderScope(ctx context.Context, a app.Application) (leadscope.Scope, error) {
	p := permission.IdentityPermissions.Orders.Orders
	return authn.ResolveLeadScope(ctx, a.LeadTeam, leadscope.Perms{ReadAll: p.ReadAll, ReadTeam: p.ReadTeam})
}

func quotationScope(ctx context.Context, a app.Application) (leadscope.Scope, error) {
	p := permission.IdentityPermissions.Orders.Quotations
	return authn.ResolveLeadScope(ctx, a.LeadTeam, leadscope.Perms{ReadAll: p.ReadAll, ReadTeam: p.ReadTeam})
}

// requireOrderInScope is the first step of every write on an order (ADR 0076 W1, W8): the
// order must be in the caller's lead scope, else 404 order_not_found (the answer of an
// order that does not exist) and the command never runs. It reports whether to go on.
// It runs after the route's own 403 and the request's 400s, and before any 409/422.
func requireOrderInScope(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenant.ID, id order.ID, op string) bool {
	scope, err := orderScope(r.Context(), a)
	if err != nil {
		internal(w, log, r, op+": scope", err)
		return false
	}
	_, err = a.Queries.GetOrder.Handle(r.Context(), query.GetOrderQuery{TenantID: tid, OrderID: id, Scope: scope})
	switch {
	case err == nil:
		return true
	case errors.Is(err, query.ErrOrderNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeOrderNotFound, "")
	default:
		internal(w, log, r, op+": scope check", err)
	}
	return false
}

// requireQuotationInScope is [requireOrderInScope] for a quotation (404 quotation_not_found).
func requireQuotationInScope(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenant.ID, id quotation.ID, op string) bool {
	scope, err := quotationScope(r.Context(), a)
	if err != nil {
		internal(w, log, r, op+": scope", err)
		return false
	}
	_, err = a.Queries.GetQuotation.Handle(r.Context(), query.GetQuotationQuery{TenantID: tid, QuotationID: id, Scope: scope})
	switch {
	case err == nil:
		return true
	case errors.Is(err, query.ErrQuotationNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeQuotationNotFound, "")
	default:
		internal(w, log, r, op+": scope check", err)
	}
	return false
}

// readQuotationDto is the single-quotation read shared by GET
// /orders/quotations/{id} and every quotation write's answer (ADR 0074), under
// the same lead scope: a quotation on a lead outside it is query.ErrQuotationNotFound.
func readQuotationDto(ctx context.Context, a app.Application, tid tenant.ID, id quotation.ID) (QuotationDto, error) {
	scope, err := quotationScope(ctx, a)
	if err != nil {
		return QuotationDto{}, err
	}
	v, err := a.Queries.GetQuotation.Handle(ctx, query.GetQuotationQuery{TenantID: tid, QuotationID: id, Scope: scope})
	if err != nil {
		return QuotationDto{}, err
	}
	return quotationToDto(*v), nil
}

// readOrderDto is [readQuotationDto] for an order (GET /orders/orders/{id}).
func readOrderDto(ctx context.Context, a app.Application, tid tenant.ID, id order.ID) (OrderDto, error) {
	scope, err := orderScope(ctx, a)
	if err != nil {
		return OrderDto{}, err
	}
	v, err := a.Queries.GetOrder.Handle(ctx, query.GetOrderQuery{TenantID: tid, OrderID: id, Scope: scope})
	if err != nil {
		return OrderDto{}, err
	}
	return orderToDto(*v), nil
}

// answerOrderChildWrite answers a write on an order's sub-resource (record payment, credit
// note, invoice) with its own envelope, to a caller who sees the order in their lead scope;
// otherwise 204 once the write committed (ADR 0074 + 0075). A failed scope check after the
// commit is logged and answers 204, never an error.
func answerOrderChildWrite(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenant.ID, id order.ID, op string, status int, body any) {
	_, err := readOrderDto(r.Context(), a, tid, id)
	switch {
	case err == nil:
		httpanswer.WriteJSON(w, status, body)
	case errors.Is(err, query.ErrOrderNotFound):
		w.WriteHeader(http.StatusNoContent)
	default:
		log.ErrorContext(r.Context(), "orders: scope check after "+op, "err", err)
		w.WriteHeader(http.StatusNoContent)
	}
}

// writeQuotationResult answers a quotation write (ADR 0074): the quotation as GET
// /orders/quotations/{id} returns it, to a caller who holds orders.quotations.read
// and sees the quotation in their lead scope; otherwise 204 once the write committed.
func writeQuotationResult(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenant.ID, id quotation.ID, op string, err error) {
	httpanswer.Answer(w, r, httpanswer.Mutation[QuotationDto]{
		Log: log, What: "orders: read quotation after " + op, Status: http.StatusOK, Err: err,
		MapErr: func(w http.ResponseWriter, err error) { mapQuotationMutation(w, log, r, err, op) },
		MayRead: func(ctx context.Context) bool {
			return authn.Satisfies(ctx, permission.IdentityPermissions.Orders.Quotations.Read)
		},
		Read: func(ctx context.Context) (QuotationDto, error) {
			return readQuotationDto(ctx, a, tid, id)
		},
		Hidden:    func(err error) bool { return errors.Is(err, query.ErrQuotationNotFound) },
		WriteJSON: httpanswer.WriteJSON,
	})
}

// writeOrderResult is [writeQuotationResult] for an order (orders.orders.read).
func writeOrderResult(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenant.ID, id order.ID, op string, err error) {
	httpanswer.Answer(w, r, httpanswer.Mutation[OrderDto]{
		Log: log, What: "orders: read order after " + op, Status: http.StatusOK, Err: err,
		MapErr: func(w http.ResponseWriter, err error) { mapOrderMutation(w, log, r, err, op) },
		MayRead: func(ctx context.Context) bool {
			return authn.Satisfies(ctx, permission.IdentityPermissions.Orders.Orders.Read)
		},
		Read: func(ctx context.Context) (OrderDto, error) {
			return readOrderDto(ctx, a, tid, id)
		},
		Hidden:    func(err error) bool { return errors.Is(err, query.ErrOrderNotFound) },
		WriteJSON: httpanswer.WriteJSON,
	})
}

// mapQuotationMutation maps a failed quotation write (err is never nil).
func mapQuotationMutation(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error, op string) {
	switch {
	case errors.Is(err, quotation.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeQuotationNotFound, "")
	case errors.Is(err, quotation.ErrInvalidTransition):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeInvalidTransition, err.Error())
	case errors.Is(err, command.ErrTermsNeedManage):
		httpanswer.WriteProblem(w, http.StatusForbidden, errCodeTermsNeedManage, err.Error())
	case errors.Is(err, textlimit.ErrInvalid):
		te, _ := textlimit.Of(err)
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, te.Code(), te.Error())
	case errors.Is(err, quotation.ErrInvalid):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeValidation, err.Error())
	default:
		internal(w, log, r, op, err)
	}
}

// mapOrderMutation maps a failed order write (err is never nil).
func mapOrderMutation(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error, op string) {
	var hold *command.CreditHoldError
	switch {
	case errors.As(err, &hold):
		reasons := make([]string, len(hold.Reasons))
		for i, rs := range hold.Reasons {
			reasons[i] = string(rs)
		}
		httpanswer.WriteJSON(w, http.StatusConflict, CreditHoldProblem{
			Problem: httpanswer.Problem{
				Type: httpanswer.ProblemType(errCodeCreditHold), Title: http.StatusText(http.StatusConflict), Status: http.StatusConflict,
				Detail: "the customer's credit is on hold", Error: errCodeCreditHold, Message: "the customer's credit is on hold",
			},
			Reasons: reasons, ExposurePaise: hold.ExposurePaise, LimitPaise: hold.LimitPaise,
		})
	case errors.Is(err, command.ErrTermsNeedManage):
		httpanswer.WriteProblem(w, http.StatusForbidden, errCodeTermsNeedManage, err.Error())
	case errors.Is(err, command.ErrCreditOverrideDenied):
		httpanswer.WriteProblem(w, http.StatusForbidden, errCodeCreditOverrideDenied, err.Error())
	case errors.Is(err, order.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeOrderNotFound, "")
	case errors.Is(err, order.ErrTokenAlreadyRecorded):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeTokenAlreadyPaid, "the token payment for this order was already recorded")
	case errors.Is(err, order.ErrStockExpired):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeStockExpired, "the order holds stock past its printed expiry; cancel the order, or return the expired batch to the maker, instead of packing it")
	case errors.Is(err, order.ErrInvalidTransition):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeInvalidTransition, err.Error())
	case errors.Is(err, payment.ErrAlreadyExistsForExternalReference):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodePaymentConflict, "")
	case errors.Is(err, textlimit.ErrInvalid):
		te, _ := textlimit.Of(err)
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, te.Code(), te.Error())
	case errors.Is(err, parcel.ErrInvalid):
		var pe *parcel.Error
		errors.As(err, &pe)
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, pe.Code, pe.Detail)
	case errors.Is(err, payment.ErrChequeUseRegister):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeChequeUseRegister, "log the cheque with POST /orders/cheques: it becomes a payment when it clears")
	case errors.Is(err, order.ErrInvalid), errors.Is(err, payment.ErrInvalid):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeValidation, err.Error())
	default:
		internal(w, log, r, op, err)
	}
}

func internal(w http.ResponseWriter, log *slog.Logger, r *http.Request, op string, err error) {
	log.ErrorContext(r.Context(), "orders: "+op, "err", err)
	httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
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
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, field+" must be a UUID")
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
		ID: v.ID, TenantID: v.TenantID, NumberDisplay: v.NumberDisplay, CustomerLeadID: v.CustomerLeadID,
		CustomerName: v.CustomerName, CustomerPhoneE164: v.CustomerPhoneE164, State: v.State,
		RevisionNumber: v.RevisionNumber, Items: viewItemsToDto(v.Items),
		SubtotalPaise: v.SubtotalPaise, TaxPaise: v.TaxPaise, GrandTotalPaise: v.GrandTotalPaise,
		RejectionReason: v.RejectionReason, CreatedAt: v.CreatedAt, CreditTermsDays: v.CreditTermsDays,
	}
}

func orderToDto(v query.OrderView) OrderDto {
	var override *CreditOverrideDto
	if v.CreditOverrideAt != nil {
		override = &CreditOverrideDto{ByMembershipID: v.CreditOverrideBy, Reason: v.CreditOverrideReason, At: *v.CreditOverrideAt}
	}
	return OrderDto{
		CreditTermsDays: v.CreditTermsDays, CreditOverride: override,
		ID: v.ID, TenantID: v.TenantID, NumberDisplay: v.NumberDisplay, ApprovedQuotationID: v.ApprovedQuotationID,
		CustomerLeadID: v.CustomerLeadID, CustomerName: v.CustomerName, CustomerPhoneE164: v.CustomerPhoneE164,
		State: v.State, Items: viewItemsToDto(v.Items),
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
