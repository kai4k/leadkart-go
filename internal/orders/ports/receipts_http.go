package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// The receipts (apply credit plan 2 Task 13): customer money received (RCT-0001), with or without bills, a token for an
// order waiting for one, its cancel and the refunds of its money on account (RFD-0001). Writes need
// orders.payments.record, reads orders.payments.read (routes in http.go); everything is narrowed by the caller's lead
// scope (ADR 0075: outside it a receipt is as one that does not exist), and every write runs its scope probe after the
// request's 400s and before any 409 or 422 (F14).

func parseReceiptID(w http.ResponseWriter, r *http.Request) (receipt.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("receiptId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidReceiptID, "receiptId must be a UUID")
		return "", false
	}
	return receipt.ID(id), true
}

// handleRecordReceipt is POST /orders/receipts: 201 {id, number}. The method is a hand method (order_transfer is the
// cancel settlement's: 422 errors.method not_allowed; a cheque is the register's: 422 cheque_payment_use_register). The
// scope probes run first: the order a token receipt names (404 order_not_found), then the customer (404 lead_not_found).
func handleRecordReceipt(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		by, operator, ok := creditAuthor(w, r)
		if !ok {
			return
		}
		var req RecordReceiptRequest
		if !decode(w, r, &req) {
			return
		}
		receivedOn, ok := requiredDate(w, "received_on", req.ReceivedOn)
		if !ok {
			return
		}
		lead, ok := bodyID(w, "customer_lead_id", req.CustomerLeadID)
		if !ok {
			return
		}
		orderID, ok := optionalBodyID(w, "order_id", req.OrderID)
		if !ok {
			return
		}
		lines, ok := applicationLines(w, req.Applications)
		if !ok {
			return
		}
		if orderID != "" && !requireOrderInScope(w, log, r, a, tid, order.ID(orderID), "record receipt") {
			return
		}
		if !requireLeadInScope(w, log, r, a, tid, lead, "record receipt") {
			return
		}
		res, err := a.Commands.RecordReceipt.Handle(r.Context(), command.RecordReceiptCommand{
			TenantID: tid, By: actor, Author: creditapplication.Author{MembershipID: by, OperatorPersonID: operator}, CustomerLeadID: lead,
			AmountPaise: req.AmountPaise, Method: req.Method, Reference: req.Reference, Notes: req.Notes, ReceivedOn: receivedOn,
			Applications: lines, OrderID: orderID,
		})
		if err != nil {
			mapCreditWrite(w, log, r, creditWrite{op: "record receipt", notFound: errCodeCreditTargetNotFound, date: "received_on"}, err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, CreatedNumberResponse{ID: res.ReceiptID.String(), Number: res.Number})
	})
}

// requireLeadInScope is the scope probe of a write that names a customer (a receipt's, an apply's party): the lead must
// be in the caller's lead scope, else 404 lead_not_found and the command never runs (F14).
func requireLeadInScope(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenant.ID, lead, op string) bool {
	scope, err := orderScope(r.Context(), a)
	if err != nil {
		internal(w, log, r, op+": scope", err)
		return false
	}
	visible, err := query.LeadVisible(r.Context(), scope, a.Leads, tenancy.ID(tid), lead)
	if err != nil {
		internal(w, log, r, op+": lead scope", err)
		return false
	}
	if !visible {
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeLeadNotFound, "")
	}
	return visible
}

// requireReceiptInScope is the scope probe of a write on a receipt: 404 receipt_not_found when it is not there or its
// customer is outside the caller's lead scope.
func requireReceiptInScope(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenant.ID, id receipt.ID, op string) bool {
	err := func() error {
		scope, err := orderScope(r.Context(), a)
		if err != nil {
			return err
		}
		return a.Queries.GetReceipt.InScope(r.Context(), query.GetReceiptQuery{TenantID: tid, ReceiptID: id, Scope: scope})
	}()
	switch {
	case err == nil:
		return true
	case errors.Is(err, query.ErrReceiptNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeReceiptNotFound, "")
	default:
		internal(w, log, r, op+": scope", err)
	}
	return false
}

// handleListReceipts is GET /orders/receipts?customer_lead_id=&order_id=&cursor=&page_size=: newest first, in the
// caller's lead scope.
func handleListReceipts(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		q := r.URL.Query()
		cursor, err := pagination.Decode(q.Get("cursor"))
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidCursor, "invalid cursor")
			return
		}
		size, ok := httpanswer.PageSize(w, q.Get("page_size"))
		if !ok {
			return
		}
		lead, ok := queryID(w, q.Get("customer_lead_id"), errCodeInvalidCustomerLead, "customer_lead_id")
		if !ok {
			return
		}
		orderID, ok := queryID(w, q.Get("order_id"), errCodeInvalidOrderID, "order_id")
		if !ok {
			return
		}
		scope, err := orderScope(r.Context(), a)
		if err != nil {
			internal(w, log, r, "list receipts: scope", err)
			return
		}
		page, err := a.Queries.ListReceipts.Handle(r.Context(), query.ListReceiptsPageQuery{TenantID: tid, Cursor: cursor, PageSize: size,
			CustomerLeadID: lead, OrderID: orderID, Scope: scope})
		if err != nil {
			internal(w, log, r, "list receipts", err)
			return
		}
		out := ListReceiptsResponse{Items: make([]ReceiptRowDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
		for _, v := range page.Items {
			out.Items = append(out.Items, receiptRowToDto(v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// queryID reads an optional UUID query value ("" = none), canonical; a bad one is 400 code naming the parameter.
func queryID(w http.ResponseWriter, raw, code, name string) (string, bool) {
	if raw == "" {
		return "", true
	}
	id, ok := authn.CanonicalID(raw)
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, code, name+" must be a UUID")
		return "", false
	}
	return id, true
}

// handleGetReceipt is GET /orders/receipts/{receiptId}.
func handleGetReceipt(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		id, ok := parseReceiptID(w, r)
		if !ok {
			return
		}
		dto, err := readReceiptDto(r.Context(), a, tid, id)
		switch {
		case errors.Is(err, query.ErrReceiptNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeReceiptNotFound, "")
		case err != nil:
			internal(w, log, r, "get receipt", err)
		default:
			httpanswer.WriteJSON(w, http.StatusOK, dto)
		}
	})
}

// readReceiptDto is the receipt read shared by its GET and every write that answers the receipt (ADR 0074).
func readReceiptDto(ctx context.Context, a app.Application, tid tenant.ID, id receipt.ID) (ReceiptDto, error) {
	scope, err := orderScope(ctx, a)
	if err != nil {
		return ReceiptDto{}, err
	}
	v, err := a.Queries.GetReceipt.Handle(ctx, query.GetReceiptQuery{TenantID: tid, ReceiptID: id, Scope: scope})
	if err != nil {
		return ReceiptDto{}, err
	}
	return receiptToDto(v), nil
}

// answerReceipt answers a write on a receipt (ADR 0074): the receipt as its GET to a holder of orders.payments.read who
// sees it in their lead scope, else 204 once the write committed.
func answerReceipt(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenant.ID, id receipt.ID, c creditWrite, err error) {
	httpanswer.Answer(w, r, httpanswer.Mutation[ReceiptDto]{
		Log: log, What: "orders: read receipt after " + c.op, Status: http.StatusOK, Err: err,
		MapErr: func(w http.ResponseWriter, err error) { mapCreditWrite(w, log, r, c, err) },
		MayRead: func(ctx context.Context) bool {
			return authn.Satisfies(ctx, permission.IdentityPermissions.Orders.Payments.Read)
		},
		Read:   func(ctx context.Context) (ReceiptDto, error) { return readReceiptDto(ctx, a, tid, id) },
		Hidden: func(err error) bool { return errors.Is(err, query.ErrReceiptNotFound) }, WriteJSON: httpanswer.WriteJSON,
	})
}

// handleCancelReceipt is POST /orders/receipts/{receiptId}/cancellations {reason, order?, money?, refund?}: 200 the
// receipt as its GET. A token receipt's order takes the person's choice by event (order_effect pending until it
// answers); money and refund go with order cancel_order only.
func handleCancelReceipt(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		by, operator, ok := creditAuthor(w, r)
		if !ok {
			return
		}
		id, ok := parseReceiptID(w, r)
		if !ok {
			return
		}
		var req CancelReceiptRequest
		if !decode(w, r, &req) {
			return
		}
		refund, ok := refundInstruction(w, req.Refund)
		if !ok {
			return
		}
		if !requireReceiptInScope(w, log, r, a, tid, id, "cancel receipt") {
			return
		}
		err := a.Commands.CancelReceipt.Handle(r.Context(), command.CancelReceiptCommand{
			TenantID: tid, By: actor, Author: creditapplication.Author{MembershipID: by, OperatorPersonID: operator}, ReceiptID: id,
			Reason: req.Reason, Order: receipt.OrderChoice(req.Order), Money: order.MoneyChoice(req.Money), Refund: refund,
			CanRefund: authn.Satisfies(r.Context(), permission.IdentityPermissions.Orders.Payments.Record),
		})
		answerReceipt(w, log, r, a, tid, id, creditWrite{op: "cancel receipt", notFound: errCodeCreditApplicationNotFound, date: "refund.refunded_on"}, err)
	})
}

// handleRefundAdvance is POST /orders/receipts/{receiptId}/refunds: money on the receipt's account paid back, 201
// {id, number}.
func handleRefundAdvance(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		by, operator, ok := creditAuthor(w, r)
		if !ok {
			return
		}
		id, ok := parseReceiptID(w, r)
		if !ok {
			return
		}
		var req RefundAdvanceRequest
		if !decode(w, r, &req) {
			return
		}
		refundedOn, ok := requiredDate(w, "refunded_on", req.RefundedOn)
		if !ok {
			return
		}
		if !requireReceiptInScope(w, log, r, a, tid, id, "refund advance") {
			return
		}
		res, err := a.Commands.RefundAdvance.Handle(r.Context(), command.RefundAdvanceCommand{
			TenantID: tid, Author: creditapplication.Author{MembershipID: by, OperatorPersonID: operator}, ReceiptID: id,
			AmountPaise: req.AmountPaise, Method: req.Method, Reference: req.Reference, Notes: req.Notes, RefundedOn: refundedOn,
		})
		if err != nil {
			mapCreditWrite(w, log, r, creditWrite{op: "refund advance", notFound: errCodeCreditApplicationNotFound, date: "refunded_on"}, err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, CreatedNumberResponse{ID: res.RefundID.String(), Number: res.Number})
	})
}

// handleReverseAdvanceRefund is POST /orders/advance-refunds/{advanceRefundId}/reversals {reason}: 200 the refund's
// receipt as its GET. The refund's customer is the scope probe (404 advance_refund_not_found).
func handleReverseAdvanceRefund(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		by, operator, ok := creditAuthor(w, r)
		if !ok {
			return
		}
		raw, ok := authn.CanonicalID(r.PathValue("advanceRefundId"))
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidAdvanceRefundID, "advanceRefundId must be a UUID")
			return
		}
		id := advancerefund.ID(raw)
		var req ReasonRequest
		if !decode(w, r, &req) {
			return
		}
		if !requireCreditRecordInScope(w, log, r, "reverse advance refund", func(ctx context.Context) error {
			scope, err := orderScope(ctx, a)
			if err != nil {
				return err
			}
			return a.Queries.CreditRecordScope.Handle(ctx, query.CreditRecordScopeQuery{TenantID: tid, AdvanceRefundID: id, Scope: scope})
		}) {
			return
		}
		receiptID, err := a.Commands.ReverseAdvanceRefund.Handle(r.Context(), command.ReverseAdvanceRefundCommand{
			TenantID: tid, Author: creditapplication.Author{MembershipID: by, OperatorPersonID: operator}, AdvanceRefundID: id, Reason: req.Reason,
		})
		answerReceipt(w, log, r, a, tid, receiptID, creditWrite{op: "reverse advance refund", notFound: errCodeCreditApplicationNotFound}, err)
	})
}

// requireCreditRecordInScope runs a reversal's scope probe (probe): an application or advance refund that is not there,
// or whose customer is outside the caller's lead scope, is its 404; the command never runs.
func requireCreditRecordInScope(w http.ResponseWriter, log *slog.Logger, r *http.Request, op string, probe func(context.Context) error) bool {
	err := probe(r.Context())
	switch {
	case err == nil:
		return true
	case errors.Is(err, creditapplication.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeCreditApplicationNotFound, "")
	case errors.Is(err, advancerefund.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeAdvanceRefundNotFound, "")
	default:
		internal(w, log, r, op+": scope", err)
	}
	return false
}

func receiptRowToDto(v query.ReceiptRowView) ReceiptRowDto {
	return ReceiptRowDto{ID: v.ID, Number: v.Number, CustomerLeadID: v.CustomerLeadID, CustomerName: v.CustomerName, AmountPaise: v.AmountPaise,
		OnAccountPaise: v.OnAccountPaise, RefundedPaise: v.RefundedPaise, Method: v.Method, Reference: v.Reference,
		ReceivedOn: v.ReceivedOn.Format(dateLayout), OrderID: v.OrderID, Earmark: v.Earmark, EarmarkReason: v.EarmarkReason,
		CancelledAt: v.CancelledAt, Stalled: v.Stalled}
}

func receiptToDto(v query.ReceiptView) ReceiptDto {
	out := ReceiptDto{ReceiptRowDto: receiptRowToDto(v.ReceiptRowView), Notes: v.Notes, CancelReason: v.CancelReason,
		CancelledByMembershipID: v.CancelledByMembershipID, CancelledByOperatorPersonID: v.CancelledByOperatorPersonID,
		CreatedByMembershipID: v.CreatedByMembershipID, CreatedAt: v.CreatedAt, FromOrderID: v.FromOrderID, FromOrderNumber: v.FromOrderNumber,
		Refunds: make([]AdvanceRefundDto, 0, len(v.Refunds))}
	if e := v.OrderEffect; e != nil {
		out.OrderEffect = &OrderEffectDto{Status: e.Status, Reason: e.Reason, OrderState: e.OrderState}
	}
	for _, f := range v.Refunds {
		out.Refunds = append(out.Refunds, AdvanceRefundDto{ID: f.ID, Number: f.Number, AmountPaise: f.AmountPaise, Method: f.Method,
			Reference: f.Reference, RefundedOn: f.RefundedOn.Format(dateLayout), ReversesID: f.ReversesID, ReversedByID: f.ReversedByID,
			Reason: f.Reason})
	}
	return out
}
