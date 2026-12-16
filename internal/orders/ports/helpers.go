package ports

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/completenesshttp"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/parcel"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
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

// decodeQuotationBody reads a quotation create or revise body strictly: an unknown field is a 400.
// That is the price-integrity guard: a line carrying unit_sale_paise, unit_mrp_paise, gst_rate_bps,
// sku or description is refused, never trusted, because every price comes from the product master.
// The body is exactly one JSON object: anything after it (a second object, stray text) is a 400 too.
// The refusal never depends on the standard library's message: any decode error is a 400; the
// message only words the detail when it names the unknown field.
func decodeQuotationBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		detail := "request body is not valid JSON"
		if msg, ok := strings.CutPrefix(err.Error(), "json: unknown field"); ok {
			detail = "unknown field" + msg + ": a line names its product, quantity and discount_bps only; every price comes from the product master"
		}
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, detail)
		return false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body carries data after the JSON object")
		return false
	}
	return true
}

// CallerOf is the acting member as the verified token states it, for the approval rule: its
// membership, rank, impersonation, and the kinds it may approve (authn.Satisfies, the token's
// effective permissions). The one reading of the token for Orders' decide rule behind the approvals
// routes; the Home builds its own caller from the same token (home/ports) and its bridge converts it.
func CallerOf(r *http.Request) approval.Caller {
	c, ok := authn.ClaimsFromContext(r.Context())
	if !ok || c == nil {
		return approval.Caller{}
	}
	ctx := r.Context()
	p := permission.IdentityPermissions.Orders
	return approval.Caller{
		MembershipID:  membership.ID(c.MembershipID),
		Rank:          c.Rank,
		Impersonating: c.IsImpersonation(),
		MayApprove: func(k approval.Kind) bool {
			switch k {
			case approval.KindDiscount:
				return authn.Satisfies(ctx, p.Discounts.Approve)
			case approval.KindWriteOff:
				return authn.Satisfies(ctx, p.WriteOffs.Approve)
			}
			return false // a kind not named here is approved by nobody
		},
	}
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
	_, ok := quotationCustomerInScope(w, log, r, a, tid, id, op)
	return ok
}

// quotationCustomerInScope is [requireQuotationInScope] that also answers the quotation's customer
// lead, read by the same scope probe: a quotation's customer never changes, so the revise command
// takes it from here instead of reading the quotation a second time (GOR-M11).
func quotationCustomerInScope(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenant.ID, id quotation.ID, op string) (string, bool) {
	scope, err := quotationScope(r.Context(), a)
	if err != nil {
		internal(w, log, r, op+": scope", err)
		return "", false
	}
	v, err := a.Queries.GetQuotation.Handle(r.Context(), query.GetQuotationQuery{TenantID: tid, QuotationID: id, Scope: scope})
	switch {
	case err == nil:
		return v.CustomerLeadID, true
	case errors.Is(err, query.ErrQuotationNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeQuotationNotFound, "")
	default:
		internal(w, log, r, op+": scope check", err)
	}
	return "", false
}

// readQuotationDto is the single-quotation read shared by GET
// /orders/quotations/{id} and every quotation write's answer (ADR 0074), under
// the same lead scope: a quotation on a lead outside it is query.ErrQuotationNotFound.
// It carries the current revision's discount against the caller's own limit.
func readQuotationDto(ctx context.Context, a app.Application, tid tenant.ID, id quotation.ID, caller approval.Caller) (QuotationDto, error) {
	scope, err := quotationScope(ctx, a)
	if err != nil {
		return QuotationDto{}, err
	}
	v, err := a.Queries.GetQuotation.Handle(ctx, query.GetQuotationQuery{TenantID: tid, QuotationID: id, Scope: scope})
	if err != nil {
		return QuotationDto{}, err
	}
	dto := quotationToDto(*v)
	var most int32
	for _, it := range v.Items {
		most = max(most, it.DiscountBps)
	}
	d, err := a.Queries.QuotationDiscount.Handle(ctx, query.QuotationDiscountQuery{
		TenantID: tid, QuotationID: v.ID, Revision: v.RevisionNumber, Bps: most, Caller: caller,
	})
	if err != nil {
		return QuotationDto{}, err
	}
	dto.Discount = &QuotationDiscountDto{Bps: d.Bps, LimitBps: d.LimitBps}
	if d.Approval != nil {
		dto.Discount.Approval = &QuotationDiscountApprovalDto{RequestID: d.Approval.RequestID, State: d.Approval.State, DecisionReason: d.Approval.DecisionReason}
	}
	return dto, nil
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
	dto := orderToDto(*v)
	if sr := v.StockRelease; sr != nil {
		dto.StockRelease = &StockReleaseDto{RequestedAt: sr.RequestedAt, Stalled: sr.Stalled}
	}
	if v.InvoiceID != "" && authn.Satisfies(ctx, permission.IdentityPermissions.Orders.Invoices.Read) {
		rv, err := a.Queries.OrderReceivable.Handle(ctx, query.OrderReceivableQuery{TenantID: tid, InvoiceID: v.InvoiceID})
		if err != nil {
			return OrderDto{}, err
		}
		if rv != nil {
			dto.Receivable = &OrderReceivableDto{
				BilledPaise: rv.BilledPaise, ReceivedPaise: rv.ReceivedPaise, CreditedPaise: rv.CreditedPaise,
				WrittenOffPaise: rv.WrittenOffPaise, ChargesPaise: rv.ChargesPaise, OutstandingPaise: rv.OutstandingPaise,
			}
		}
	}
	if authn.Satisfies(ctx, permission.IdentityPermissions.Orders.Payments.Read) {
		res, err := a.Queries.OrderToken.Handle(ctx, query.OrderTokenQuery{TenantID: tid, Order: *v})
		if err != nil {
			return OrderDto{}, err
		}
		if tv := res.Token; tv != nil {
			dto.Token = &OrderTokenDto{Kind: tv.Kind, ReceiptID: tv.ReceiptID, PaymentID: tv.PaymentID, Number: tv.Number, AmountPaise: tv.AmountPaise,
				AppliedPaise: tv.AppliedPaise, Earmark: tv.Earmark, Applying: tv.Applying, Stalled: tv.Stalled}
		}
		for _, s := range res.StalledReceipts {
			dto.StalledReceipts = append(dto.StalledReceipts, StalledReceiptDto{ReceiptID: s.ReceiptID, Number: s.Number, Earmark: s.Earmark,
				WaitingSince: s.Since})
		}
		effects, err := a.Queries.OrderReceiptEffects.Handle(ctx, query.OrderReceiptEffectsQuery{TenantID: tid, OrderID: v.ID})
		if err != nil {
			return OrderDto{}, err
		}
		for _, e := range effects {
			dto.ReceiptEffects = append(dto.ReceiptEffects, ReceiptEffectDto{ReceiptID: e.ReceiptID, ReceiptNumber: e.ReceiptNumber,
				Status: query.OrderEffectFailed, Reason: e.Reason, OrderState: e.OrderState, OccurredAt: e.OccurredAt})
		}
		cancelled, err := a.Queries.OrderCancellation.Handle(ctx, query.OrderCancellationQuery{TenantID: tid, Order: *v})
		if err != nil {
			return OrderDto{}, err
		}
		if c := cancelled.Cancellation; c != nil {
			dto.Cancellation = &CancellationDto{Money: c.Money, Settlement: c.Settlement, FailureReason: c.FailureReason, KeptPaise: c.KeptPaise,
				RefundedPaise: c.RefundedPaise, Stalled: c.Stalled, ReturnedAfterSettlementPaise: c.ReturnedAfterSettlementPaise,
				TransferReceiptID: c.TransferReceiptID}
		}
	}
	return dto, nil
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
			return readQuotationDto(ctx, a, tid, id, CallerOf(r))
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
	case mapPricing(w, err):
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

// creditNoteToDto is the wire shape of a credit note, with its GST by line and head (GOR-I6).
func creditNoteToDto(v query.CreditNoteView) CreditNoteDto {
	lines := make([]CreditNoteLineDto, 0, len(v.Lines))
	for _, l := range v.Lines {
		lines = append(lines, CreditNoteLineDto(l))
	}
	return CreditNoteDto{
		ID: v.ID, OrderID: v.OrderID, InvoiceID: v.InvoiceID, NumberDisplay: v.NumberDisplay, Kind: v.Kind, Reason: v.Reason,
		TaxableValuePaise: v.TaxableValuePaise, CGSTPaise: v.CGSTPaise, SGSTPaise: v.SGSTPaise, IGSTPaise: v.IGSTPaise,
		RoundOffPaise: v.RoundOffPaise, AmountPaise: v.AmountPaise, Lines: lines, IssuedAt: v.IssuedAt,
	}
}

// mapPricing answers a pricing refusal of a quotation (the product master, the parties and the
// company's discount rules) and reports whether err was one. A field the quote needs and a record
// misses (a product's HSN, GST rate or MRP; the company's GSTIN; the customer's state) is the one 422
// missing_field naming the record.
func mapPricing(w http.ResponseWriter, err error) bool {
	if completenesshttp.WriteProblem(w, err) {
		return true
	}
	code := ""
	switch {
	case errors.Is(err, quotation.ErrProductNotFound):
		code = errCodeProductNotFound
	case errors.Is(err, quotation.ErrProductInactive):
		code = errCodeProductInactive
	case errors.Is(err, quotation.ErrProductUnpriced):
		code = errCodeProductUnpriced
	case errors.Is(err, quotation.ErrDiscountDisabled):
		code = errCodeDiscountDisabled
	case errors.Is(err, quotation.ErrDiscountOverCap):
		code = errCodeDiscountOverCompanyCap
	case errors.Is(err, quotation.ErrRateOverrideNotAllowed):
		code = errCodeRateOverrideNotAllowed
	default:
		return false
	}
	httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, code, err.Error())
	return true
}

// mapOrderMutation maps a failed order write (err is never nil).
func mapOrderMutation(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error, op string) {
	var hold *command.CreditHoldError
	switch {
	case mapCancelMoney(w, err):
		// a cancel's money refusal (Task 10)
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
			Reasons: reasons, ExposurePaise: hold.ExposurePaise, LimitPaise: hold.LimitPaise, CreditToApplyPaise: hold.CreditToApplyPaise,
		})
	case errors.Is(err, command.ErrTermsNeedManage):
		httpanswer.WriteProblem(w, http.StatusForbidden, errCodeTermsNeedManage, err.Error())
	case errors.Is(err, command.ErrCreditOverrideDenied):
		httpanswer.WriteProblem(w, http.StatusForbidden, errCodeCreditOverrideDenied, err.Error())
	case errors.Is(err, order.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeOrderNotFound, "")
	case errors.Is(err, order.ErrStockExpired):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeStockExpired, "the order holds stock past its printed expiry; cancel the order, or return the expired batch to the maker, instead of packing it")
	case errors.Is(err, order.ErrDispatchInProgress):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeOrderDispatchInProgress, "the order is being dispatched; it can be cancelled once the dispatch has settled")
	case errors.Is(err, order.ErrStockReleasePending):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeOrderStockReleasePending, "the order's stock is still being released after it went back to quotation; try again in a moment")
	case errors.Is(err, order.ErrTokenWithdrawn):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeOrderTokenWithdrawn, "the money that paid the order's token was taken away; the order cannot be confirmed until a token is in place again or the order is changed")
	case errors.Is(err, order.ErrInvalidTransition):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeInvalidTransition, err.Error())
	case errors.Is(err, payment.ErrAlreadyExistsForExternalReference):
		// a cancel's refund by a reference another payment has already (ruling C2)
		httpanswer.WriteProblem(w, http.StatusConflict, errCodePaymentConflict, "")
	case errors.Is(err, receivable.ErrOpening):
		// a cancel of an invoiced order whose receivable has not opened yet (F4)
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeReceivableOpening, receivable.ErrOpening.Error())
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
func toCmdItems(w http.ResponseWriter, in []QuotationLineRequest) ([]command.QuotationLine, bool) {
	out := make([]command.QuotationLine, len(in))
	for i, li := range in {
		product, ok := canonicalBodyID(w, "items[].product_id", li.ProductID)
		if !ok {
			return nil, false
		}
		out[i] = command.QuotationLine{ProductID: product, Quantity: li.Quantity, DiscountBps: li.DiscountBps, RatePaise: li.UnitRatePaise}
	}
	return out, true
}

func viewItemsToDto(in []query.LineItemView) []LineItemDto {
	out := make([]LineItemDto, len(in))
	for i, li := range in {
		out[i] = LineItemDto{
			ProductID: li.ProductID, SKU: li.SKU, Description: li.Description,
			Quantity: li.Quantity, UnitMrpPaise: li.UnitMrpPaise,
			ListRatePaise: li.ListRatePaise, DiscountBps: li.DiscountBps,
			UnitSalePaise: li.UnitSalePaise, GstRateBps: li.GstRateBps, HSN: li.HSN, RateOverridden: li.RateOverridden,
		}
	}
	return out
}

func salesTaxToDto(v query.TaxView) SalesTaxDto {
	return SalesTaxDto{
		PlaceOfSupply: v.PlaceOfSupply, CompanyStateCode: v.CompanyState,
		CGSTPaise: v.CGSTPaise, SGSTPaise: v.SGSTPaise, IGSTPaise: v.IGSTPaise, RoundOffPaise: v.RoundOffPaise,
	}
}

func approvalToDto(v query.ApprovalView) ApprovalDto {
	return ApprovalDto{
		ID: v.ID, Kind: v.Kind, State: v.State, Ref: v.Ref, QuotationID: v.QuotationID, RevisionNumber: v.RevisionNumber,
		OrderID: v.OrderID, InvoiceID: v.InvoiceID, CustomerLeadID: v.CustomerLeadID, CustomerName: v.CustomerName,
		Value: v.RequestedValue, Limit: v.LimitAtRequest, RequesterID: v.RequesterID, RequesterName: v.RequesterName,
		Reason: v.Reason, DecidedByID: v.DecidedByID, DecidedByName: v.DecidedByName, DecidedAt: v.DecidedAt,
		DecisionReason: v.DecisionReason, WriteOffID: v.WriteOffID, CreatedAt: v.CreatedAt,
		CanDecide: v.CanDecide, CanWithdraw: v.CanWithdraw,
	}
}

func quotationToDto(v query.QuotationView) QuotationDto {
	return QuotationDto{
		ID: v.ID, TenantID: v.TenantID, NumberDisplay: v.NumberDisplay, CustomerLeadID: v.CustomerLeadID,
		CustomerName: v.CustomerName, CustomerPhoneE164: v.CustomerPhoneE164, State: v.State,
		RevisionNumber: v.RevisionNumber, Items: viewItemsToDto(v.Items),
		SubtotalPaise: v.SubtotalPaise, TaxPaise: v.TaxPaise, GrandTotalPaise: v.GrandTotalPaise, SalesTaxDto: salesTaxToDto(v.Tax),
		RejectionReason: v.RejectionReason, CreatedAt: v.CreatedAt, CreditTermsDays: v.CreditTermsDays,
	}
}

func orderToDto(v query.OrderView) OrderDto {
	var override *CreditOverrideDto
	if v.CreditOverrideAt != nil {
		override = &CreditOverrideDto{ByMembershipID: v.CreditOverrideBy, ByName: v.CreditOverrideByName, Reason: v.CreditOverrideReason, At: *v.CreditOverrideAt}
	}
	return OrderDto{
		CreditTermsDays: v.CreditTermsDays, CreditOverride: override,
		ID: v.ID, TenantID: v.TenantID, NumberDisplay: v.NumberDisplay, ApprovedQuotationID: v.ApprovedQuotationID,
		CustomerLeadID: v.CustomerLeadID, CustomerName: v.CustomerName, CustomerPhoneE164: v.CustomerPhoneE164,
		State: v.State, Items: viewItemsToDto(v.Items),
		SubtotalPaise: v.SubtotalPaise, TaxPaise: v.TaxPaise, GrandTotalPaise: v.GrandTotalPaise, SalesTaxDto: salesTaxToDto(v.Tax),
		InvoiceID: v.InvoiceID, ConsignmentNoteID: v.ConsignmentNoteID,
		ConfirmedAt: v.ConfirmedAt, PackedAt: v.PackedAt, InvoicedAt: v.InvoicedAt,
		DispatchedAt: v.DispatchedAt, DeliveredAt: v.DeliveredAt, CompletedAt: v.CompletedAt,
		CancelledAt: v.CancelledAt, CancellationReason: v.CancellationReason, CreatedAt: v.CreatedAt,
	}
}

func invoiceToDto(v query.InvoiceView) InvoiceDto {
	return InvoiceDto{
		ID: v.ID, OrderID: v.OrderID, NumberDisplay: v.NumberDisplay, Items: viewItemsToDto(v.Items),
		SubtotalPaise: v.SubtotalPaise, TaxPaise: v.TaxPaise, GrandTotalPaise: v.GrandTotalPaise, SalesTaxDto: salesTaxToDto(v.Tax),
		TaxLines: taxLinesToDto(v.TaxLines), IssuedAt: v.IssuedAt, IssuedByOperatorPersonID: v.IssuedByOperatorPersonID,
	}
}

func taxLinesToDto(lines []query.TaxLineView) []TaxLineDto {
	out := make([]TaxLineDto, len(lines))
	for i, l := range lines {
		out[i] = TaxLineDto(l)
	}
	return out
}

func paymentToDto(v query.PaymentView) PaymentDto {
	return PaymentDto{
		ID: v.ID, OrderID: v.OrderID, Kind: v.Kind, Method: v.Method,
		AmountPaise: v.AmountPaise, ExternalReference: v.ExternalReference, ReceivedAt: v.ReceivedAt,
	}
}

// writeChequesInHand answers 409 order_has_cheques_in_hand with the cheques allocated to the order still in hand or
// deposited (F3b): the person hands them back or re-allocates them, then cancels.
func writeChequesInHand(w http.ResponseWriter, e *order.ChequesInHandError) {
	const msg = "cheques for this order are still in hand or deposited; hand them back or allocate them elsewhere, then cancel"
	out := make([]ChequeInHandDto, len(e.Cheques))
	for i, c := range e.Cheques {
		out[i] = ChequeInHandDto(c)
	}
	httpanswer.WriteJSON(w, http.StatusConflict, ChequesInHandProblem{
		Problem: httpanswer.Problem{
			Type: httpanswer.ProblemType(errCodeOrderHasChequesInHand), Title: http.StatusText(http.StatusConflict), Status: http.StatusConflict,
			Detail: msg, Error: errCodeOrderHasChequesInHand, Message: msg,
		},
		Cheques: out,
	})
}

// mapCancelMoney answers a cancel's money refusal and reports whether err was one: a field (errors.money, errors.refund,
// errors["refund.method"], errors["refund.refunded_on"]: 422 validation_failed), cheques still in hand for the order
// (409 order_has_cheques_in_hand), a refund without the right to record payments (403 permission_required).
func mapCancelMoney(w http.ResponseWriter, err error) bool {
	var (
		field   *command.FieldError
		cheques *order.ChequesInHandError
	)
	switch {
	case errors.As(err, &field):
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeValidation, map[string][]string{field.Field: {field.Reason}})
	case errors.As(err, &cheques):
		writeChequesInHand(w, cheques)
	case errors.Is(err, command.ErrRefundNotPermitted):
		httpanswer.WriteProblem(w, http.StatusForbidden, errCodeNotPermitted, "a refund needs the right to record payments")
	default:
		return false
	}
	return true
}

// ----- apply credit plan 2 Task 13: receipts, applications, advance refunds ---------------

// bodyID reads a UUID a body names, canonical (an upper-case id is the same record), answering 422 validation_failed
// with errors[field] = [invalid_id] for anything else, an empty one included (purchase's rule for a body id).
func bodyID(w http.ResponseWriter, field, raw string) (string, bool) {
	id, ok := authn.CanonicalID(raw)
	if !ok {
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeValidation, map[string][]string{field: {errCodeInvalidID}})
		return "", false
	}
	return id, true
}

// optionalBodyID is [bodyID] for an id the body may leave out: an empty one stays empty.
func optionalBodyID(w http.ResponseWriter, field, raw string) (string, bool) {
	if raw == "" {
		return "", true
	}
	return bodyID(w, field, raw)
}

// requiredDate reads a date a body must name: empty is 422 validation_failed errors[field] = [required], malformed 400
// invalid_date ([parseDate]).
func requiredDate(w http.ResponseWriter, field, raw string) (time.Time, bool) {
	d, ok := parseDate(w, field, raw)
	if ok && d.IsZero() {
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeValidation, map[string][]string{field: {"required"}})
		return time.Time{}, false
	}
	return d, ok
}

// refundInstruction reads a cancel's refund instruction (nil for none): its date is YYYY-MM-DD (400 invalid_date
// naming refund.refunded_on); an instruction without one is the command's 422 (refund.refunded_on required).
func refundInstruction(w http.ResponseWriter, in *RefundInstruction) (*order.RefundInstruction, bool) {
	if in == nil {
		return nil, true
	}
	on, ok := parseDate(w, "refund.refunded_on", in.RefundedOn)
	if !ok {
		return nil, false
	}
	return &order.RefundInstruction{Method: in.Method, Reference: in.Reference, RefundedOn: on}, true
}

// applicationLines maps the wire's application lines onto the command's, each target id canonical ([bodyID], keyed
// applications[i].target_id); a target_kind outside invoice | opening is the command's 422.
func applicationLines(w http.ResponseWriter, in []ApplicationLineDto) ([]creditapplication.Line, bool) {
	out := make([]creditapplication.Line, 0, len(in))
	for i, l := range in {
		id, ok := bodyID(w, fmt.Sprintf("applications[%d].target_id", i), l.TargetID)
		if !ok {
			return nil, false
		}
		out = append(out, creditapplication.Line{TargetKind: creditapplication.TargetKind(l.TargetKind), TargetID: id, AmountPaise: l.AmountPaise})
	}
	return out, true
}

// creditRefusal is one typed refusal of the credit writes and its answer.
type creditRefusal struct {
	target error
	status int
	code   string
}

// creditRefusals is searched in order with errors.Is, after the refusals with a body of their own ([mapCreditWrite]).
// The settlement vocabulary is plan 1's (settlement.Code*), with the statuses of the Global Constraints.
var creditRefusals = []creditRefusal{
	{receipt.ErrNotFound, http.StatusNotFound, errCodeReceiptNotFound},
	{advancerefund.ErrNotFound, http.StatusNotFound, errCodeAdvanceRefundNotFound},
	{order.ErrNotFound, http.StatusNotFound, errCodeOrderNotFound},
	{command.ErrRefundNotPermitted, http.StatusForbidden, errCodeNotPermitted},
	{receipt.ErrDuplicateReference, http.StatusConflict, errCodePaymentConflict},
	{payment.ErrAlreadyExistsForExternalReference, http.StatusConflict, errCodePaymentConflict},
	{receipt.ErrAlreadyCancelled, http.StatusConflict, settlement.CodeAlreadyCancelled},
	{receipt.ErrEarmarkPending, http.StatusConflict, errCodeReceiptTokenPending},
	{receipt.ErrRefunded, http.StatusConflict, errCodeReceiptRefunded},
	{order.ErrNotAwaitingToken, http.StatusConflict, errCodeOrderNotAwaitingToken},
	{order.ErrCancelled, http.StatusConflict, errCodeOrderNotAwaitingToken},
	{command.ErrOrderChoiceNotAllowed, http.StatusConflict, errCodeOrderChoiceNotAllowed},
	{receivable.ErrOpening, http.StatusConflict, errCodeReceivableOpening},
	{creditapplication.ErrExceedsCredit, http.StatusConflict, settlement.CodeExceedsCredit},
	{creditapplication.ErrExceedsOutstanding, http.StatusConflict, settlement.CodeExceedsOutstanding},
	{creditapplication.ErrTargetNotOpen, http.StatusConflict, settlement.CodeTargetNotOpen},
	{creditapplication.ErrSourceNotCredit, http.StatusConflict, settlement.CodeSourceNotCredit},
	{creditapplication.ErrAlreadyReversed, http.StatusConflict, settlement.CodeAlreadyReversed},
	{advancerefund.ErrAlreadyReversed, http.StatusConflict, settlement.CodeAlreadyReversed},
	{creditapplication.ErrNotReversible, http.StatusConflict, settlement.CodeReversalNotReversible},
	{advancerefund.ErrNotReversible, http.StatusConflict, settlement.CodeReversalNotReversible},
	{creditapplication.ErrNotSameParty, http.StatusUnprocessableEntity, settlement.CodeNotSameParty},
	{creditapplication.ErrAppliedBeforeDocument, http.StatusUnprocessableEntity, settlement.CodeAppliedBeforeDocument},
	{receipt.ErrChequeUseRegister, http.StatusUnprocessableEntity, errCodeChequeUseRegister},
}

// creditRefusalFor is the first row of [creditRefusals] err wraps.
func creditRefusalFor(err error) (creditRefusal, bool) {
	for _, f := range creditRefusals {
		if errors.Is(err, f.target) {
			return f, true
		}
	}
	return creditRefusal{}, false
}

// creditWrite names what a credit write's refusals refer to: the 404 code of a credit application or opening/invoice
// source that is not there (creditapplication.ErrNotFound: credit_application_not_found on a reversal, credit_source_not_found
// on an apply), and the date field a day after the business day is (date_in_future).
type creditWrite struct {
	op       string
	notFound string
	date     string
}

// mapCreditWrite answers a failed credit write (err is never nil), in this order: a line's refusal on its field
// (errors["applications[i].<field>"]; a target that is not there is 404 credit_target_not_found); a field's refusal (422
// validation_failed errors[field]); cheques still in hand for the order (409 order_has_cheques_in_hand with the
// cheques); an order_transfer by hand (422 errors.method not_allowed); applications on a receipt for an order (422
// errors.applications not_allowed); a day after the business day (422 date_in_future on the date field); a credit
// application or source that is not there (404); then [creditRefusals]; a text past its limit (its own code); an
// aggregate's invalid input (422 validation_failed). Anything else is logged and answers 500.
func mapCreditWrite(w http.ResponseWriter, log *slog.Logger, r *http.Request, c creditWrite, err error) {
	switch {
	case writeCreditLineRefusal(w, err):
	case mapCancelMoney(w, err):
		// a field (errors[field]), cheques in hand for the order, a refund without the right
	case errors.Is(err, receipt.ErrTransferBySettlementOnly):
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeValidation, map[string][]string{"method": {"not_allowed"}})
	case errors.Is(err, receipt.ErrEarmarkTakesNoApplications):
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeValidation, map[string][]string{"applications": {"not_allowed"}})
	case errors.Is(err, command.ErrFutureDate):
		httpanswer.WriteFieldProblem(w, http.StatusUnprocessableEntity, errCodeDateInFuture, err.Error(), map[string][]string{c.date: {errCodeDateInFuture}})
	case errors.Is(err, creditapplication.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, c.notFound, "")
	default:
		mapCreditSentinel(w, log, r, c.op, err)
	}
}

// mapCreditSentinel is the tail of [mapCreditWrite]: the table, a text past its limit, an invalid input, else 500.
func mapCreditSentinel(w http.ResponseWriter, log *slog.Logger, r *http.Request, op string, err error) {
	if f, ok := creditRefusalFor(err); ok {
		httpanswer.WriteProblem(w, f.status, f.code, err.Error())
		return
	}
	if te, ok := textlimit.Of(err); ok {
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, te.Code(), te.Error())
		return
	}
	for _, invalid := range []error{receipt.ErrInvalid, creditapplication.ErrInvalid, advancerefund.ErrInvalid, order.ErrInvalid, payment.ErrInvalid} {
		if errors.Is(err, invalid) {
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeValidation, err.Error())
			return
		}
	}
	internal(w, log, r, op, err)
}

// writeCreditLineRefusal answers a line's refusal (a *settlement.LineError) on its field and reports whether err was
// one: a target that is not there is 404 credit_target_not_found, any other the wrapped refusal's status and code.
func writeCreditLineRefusal(w http.ResponseWriter, err error) bool {
	le, ok := errors.AsType[*settlement.LineError](err)
	if !ok {
		return false
	}
	status, code := http.StatusNotFound, errCodeCreditTargetNotFound
	if !errors.Is(le.Err, creditapplication.ErrNotFound) {
		f, known := creditRefusalFor(le.Err)
		if !known {
			return false
		}
		status, code = f.status, f.code
	}
	httpanswer.WriteFieldProblem(w, status, code, err.Error(), map[string][]string{fmt.Sprintf("applications[%d].%s", le.Index, le.Field): {code}})
	return true
}
