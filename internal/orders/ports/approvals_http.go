package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/impersonationrefusal"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/writeoff"
)

// The discount and write-off approval handlers (routes in [AddRoutes]). The decide routes check the
// kind's approving permission (orders.discounts.approve / orders.write_offs.approve) themselves: the
// kind is known only once the request is read. They and the reads are the caller's own tenant's (no
// operator scope), and an impersonation session may not decide (as for permission requests).

func parseApprovalID(w http.ResponseWriter, r *http.Request) (approval.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("approvalId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidApprovalID, "approvalId must be a UUID")
		return "", false
	}
	return approval.ID(id), true
}

type approvalAnswer struct {
	status int
	code   string
}

// approvalRefusalOf is the answer of a refused approval write, when err is one.
func approvalRefusalOf(err error) (approvalAnswer, bool) {
	for _, c := range []struct {
		target error
		answer approvalAnswer
	}{
		{approval.ErrNotFound, approvalAnswer{http.StatusNotFound, errCodeApprovalNotFound}},
		{approval.ErrWithinLimit, approvalAnswer{http.StatusConflict, errCodeWithinLimit}},
		{approval.ErrAlreadyPending, approvalAnswer{http.StatusConflict, errCodeApprovalPending}},
		{approval.ErrAlreadyApproved, approvalAnswer{http.StatusConflict, errCodeAlreadyApproved}},
		{approval.ErrInvalidTransition, approvalAnswer{http.StatusConflict, errCodeInvalidTransition}},
		{approval.ErrSelfDecision, approvalAnswer{http.StatusForbidden, errCodeSelfDecision}},
		{approval.ErrNotSenior, approvalAnswer{http.StatusForbidden, errCodeNotSenior}},
		{approval.ErrNotAbove, approvalAnswer{http.StatusNotFound, errCodeApprovalNotFound}},
		{approval.ErrNotPermitted, approvalAnswer{http.StatusForbidden, errCodeNotPermitted}},
		{approval.ErrOverDeciderLimit, approvalAnswer{http.StatusForbidden, errCodeOverDeciderLimit}},
		{approval.ErrNotRequester, approvalAnswer{http.StatusForbidden, errCodeNotRequester}},
		{writeoff.ErrExceedsOutstanding, approvalAnswer{http.StatusUnprocessableEntity, errCodeExceedsOutstanding}},
		{writeoff.ErrTooMany, approvalAnswer{http.StatusUnprocessableEntity, errCodeWriteOffLimitReached}},
		{command.ErrInvoiceNotFound, approvalAnswer{http.StatusConflict, errCodeNoInvoice}},
		{receivable.ErrOpening, approvalAnswer{http.StatusConflict, errCodeReceivableOpening}},
		{command.ErrWriteOffOutlived, approvalAnswer{http.StatusConflict, errCodeWriteOffOutlived}},
		{quotation.ErrNotFound, approvalAnswer{http.StatusNotFound, errCodeQuotationNotFound}},
		{quotation.ErrInvalidTransition, approvalAnswer{http.StatusConflict, errCodeInvalidTransition}},
		{approval.ErrInvalid, approvalAnswer{http.StatusUnprocessableEntity, errCodeApprovalInvalid}},
		{writeoff.ErrInvalid, approvalAnswer{http.StatusUnprocessableEntity, errCodeWriteOffInvalid}},
		{writeoff.ErrNotFound, approvalAnswer{http.StatusNotFound, errCodeWriteOffNotFound}},
		{writeoff.ErrAlreadyReversed, approvalAnswer{http.StatusConflict, errCodeWriteOffReversed}},
		{writeoff.ErrNotReversible, approvalAnswer{http.StatusConflict, errCodeWriteOffNotReversible}},
	} {
		if errors.Is(err, c.target) {
			return c.answer, true
		}
	}
	return approvalAnswer{}, false
}

// mapApproval answers a refusal of an approval write (err is never nil).
func mapApproval(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error, op string) {
	if errors.Is(err, impersonationrefusal.Err) {
		httpanswer.WriteImpersonationRefused(w)
		return
	}
	if a, ok := approvalRefusalOf(err); ok {
		httpanswer.WriteProblem(w, a.status, a.code, err.Error())
		return
	}
	if errors.Is(err, textlimit.ErrInvalid) {
		te, _ := textlimit.Of(err)
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, te.Code(), te.Error())
		return
	}
	if mapPricing(w, err) {
		return
	}
	mapOrderMutation(w, log, r, err, op)
}

func handleRequestDiscountApproval(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, id, ok := actorTenantQuotation(w, r)
		if !ok {
			return
		}
		var req RequestDiscountApprovalRequest
		if !decode(w, r, &req) {
			return
		}
		if !requireQuotationInScope(w, log, r, a, tid, id, "request discount approval") {
			return
		}
		reqID, err := a.Commands.RequestDiscountApproval.Handle(r.Context(), command.RequestDiscountApprovalCommand{
			TenantID: tid, QuotationID: id, Requester: CallerOf(r), Reason: req.Reason,
		})
		if err != nil {
			mapApproval(w, log, r, err, "request discount approval")
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, CreatedIDResponse{ID: reqID.String()})
	})
}

func handlePostWriteOff(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, orderID, ok := actorTenantOrder(w, r)
		if !ok {
			return
		}
		var req PostWriteOffRequest
		if !decode(w, r, &req) {
			return
		}
		if !requireOrderInScope(w, log, r, a, tid, orderID, "post write-off") {
			return
		}
		res, err := a.Commands.PostWriteOff.Handle(r.Context(), command.PostWriteOffCommand{
			TenantID: tid, OrderID: orderID, AmountPaise: req.AmountPaise, Reason: req.Reason, PostedBy: CallerOf(r),
		})
		if err != nil {
			mapApproval(w, log, r, err, "post write-off")
			return
		}
		status := "pending_approval"
		if res.Posted {
			status = "posted"
		}
		answerOrderChildWrite(w, log, r, a, tid, orderID, "post write-off", http.StatusCreated, PostWriteOffResponse{ID: res.ID, Status: status})
	})
}

func handleReverseWriteOff(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, orderID, ok := actorTenantOrder(w, r)
		if !ok {
			return
		}
		writeOffID, err := uuid.Parse(r.PathValue("writeOffId"))
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeWriteOffNotFound, "")
			return
		}
		var req ReverseWriteOffRequest
		if !decode(w, r, &req) {
			return
		}
		if !requireOrderInScope(w, log, r, a, tid, orderID, "reverse write-off") {
			return
		}
		id, err := a.Commands.ReverseWriteOff.Handle(r.Context(), command.ReverseWriteOffCommand{
			TenantID: tid, OrderID: orderID, WriteOffID: writeoff.ID(writeOffID.String()), Reason: req.Reason, By: CallerOf(r),
		})
		if err != nil {
			mapApproval(w, log, r, err, "reverse write-off")
			return
		}
		answerOrderChildWrite(w, log, r, a, tid, orderID, "reverse write-off", http.StatusCreated, CreatedIDResponse{ID: id.String()})
	})
}

func handleListWriteOffs(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		id, ok := parseOrderID(w, r)
		if !ok {
			return
		}
		q := r.URL.Query()
		cursor, err := pagination.Decode(q.Get("cursor"), pagination.BindTenant(pagination.ListOrdersWriteOffs, effTenant))
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidCursor, "invalid cursor")
			return
		}
		size, ok := httpanswer.PageSize(w, q.Get("page_size"))
		if !ok {
			return
		}
		scope, err := orderScope(r.Context(), a)
		if err != nil {
			internal(w, log, r, "list write-offs: scope", err)
			return
		}
		page, err := a.Queries.ListWriteOffsByOrder.Handle(r.Context(), query.ListWriteOffsByOrderQuery{
			TenantID: tenancy.ID(effTenant), OrderID: id, Scope: scope, Cursor: cursor, PageSize: size,
		})
		if errors.Is(err, query.ErrOrderNotFound) {
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeOrderNotFound, "")
			return
		}
		if err != nil {
			internal(w, log, r, "list write-offs", err)
			return
		}
		out := ListWriteOffsResponse{Items: make([]WriteOffDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
		for _, v := range page.Items {
			out.Items = append(out.Items, WriteOffDto{
				ID: v.ID, OrderID: v.OrderID, InvoiceID: v.InvoiceID, NumberDisplay: v.NumberDisplay,
				AmountPaise: v.AmountPaise, Reason: v.Reason, ApprovalRequestID: v.ApprovalRequestID, IssuedAt: v.IssuedAt,
				ReversesID: v.ReversesID, ReversedByID: v.ReversedByID,
			})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

func handleListApprovals(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		q := r.URL.Query()
		box := q.Get("box")
		if box != query.BoxToDecide && box != query.BoxMine {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBox, "box must be to_decide or mine")
			return
		}
		var kind approval.Kind
		if raw := q.Get("kind"); raw != "" || box == query.BoxToDecide {
			k, err := approval.ParseKind(raw)
			if err != nil {
				httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidKind, "kind must be discount or write_off")
				return
			}
			kind = k
		}
		list, ok := parseApprovalList(w, r, log, pagination.BindTenant(query.ApprovalsList(box), tid))
		if !ok {
			return
		}
		list.TenantID, list.Caller, list.Box, list.Kind = tid, CallerOf(r), box, kind
		page, err := a.Queries.ListApprovals.Handle(r.Context(), list)
		if err != nil {
			internal(w, log, r, "list approvals", err)
			return
		}
		out := ListApprovalsResponse{Items: make([]ApprovalDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor, Sort: list.Sort.String()}
		for _, v := range page.Items {
			out.Items = append(out.Items, approvalToDto(v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// readApprovalDto is the single read shared by GET approvals/{id} and the decide answers.
func readApprovalDto(r *http.Request, a app.Application, tid tenancy.ID, id approval.ID) (ApprovalDto, error) {
	v, err := a.Queries.GetApproval.Handle(r.Context(), query.GetApprovalQuery{TenantID: tid, ID: id, Caller: CallerOf(r)})
	if err != nil {
		return ApprovalDto{}, err
	}
	return approvalToDto(*v), nil
}

// handleQuotationPricingRules is GET /orders/quotations/pricing-rules: the caller's own limit, the
// company's discount switch and cap, and whether a typed rate is taken from them (APR-I8).
func handleQuotationPricingRules(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		v, err := a.Queries.PricingRules.Handle(r.Context(), query.PricingRulesQuery{
			TenantID: tid, Caller: CallerOf(r),
			MayOverrideRate: authn.Satisfies(r.Context(), permission.IdentityPermissions.Orders.Quotations.OverrideRate),
		})
		if err != nil {
			internal(w, log, r, "quotation pricing rules", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, QuotationPricingRulesDto{
			LimitBps: v.LimitBps, DiscountEnabled: v.DiscountEnabled, CapBps: v.CapBps, RateOverrideAllowed: v.RateOverrideAllowed,
		})
	})
}

func handleGetApproval(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		id, ok := parseApprovalID(w, r)
		if !ok {
			return
		}
		dto, err := readApprovalDto(r, a, tid, id)
		switch {
		case errors.Is(err, query.ErrApprovalNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeApprovalNotFound, "")
		case err != nil:
			internal(w, log, r, "get approval", err)
		default:
			httpanswer.WriteJSON(w, http.StatusOK, dto)
		}
	})
}

func handleDecideApproval(log *slog.Logger, a app.Application, action command.DecideAction) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		id, ok := parseApprovalID(w, r)
		if !ok {
			return
		}
		var reason string
		if action == command.ActionReject {
			var req RejectApprovalRequest
			if !decode(w, r, &req) {
				return
			}
			reason = req.Reason
		}
		err := a.Commands.DecideApproval.Handle(r.Context(), command.DecideApprovalCommand{
			TenantID: tid, RequestID: id, Action: action, Reason: reason, Caller: CallerOf(r),
		})
		httpanswer.Answer(w, r, httpanswer.Mutation[ApprovalDto]{
			Log: log, What: "orders: read approval after " + string(action), Status: http.StatusOK, Err: err,
			MapErr:    func(w http.ResponseWriter, err error) { mapApproval(w, log, r, err, string(action)+" approval") },
			MayRead:   func(_ context.Context) bool { return true },
			Read:      func(_ context.Context) (ApprovalDto, error) { return readApprovalDto(r, a, tid, id) },
			Hidden:    func(err error) bool { return errors.Is(err, query.ErrApprovalNotFound) },
			WriteJSON: httpanswer.WriteJSON,
		})
	})
}
