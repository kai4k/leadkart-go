package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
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
// scope (ADR 0075: outside it a receipt is as one that does not exist). Every write runs its scope probe (credit_scope.go)
// as soon as the ids the probe reads parse, before any other check of the body (F14, review M4): only a body that is no
// JSON (400) or whose probed ids are no UUIDs (422 invalid_id) answers first.

// parseReceiptID reads the receiptId path value, answering 400 invalid_id for one that is no UUID (the one path-id rule,
// purchase's twin's).
func parseReceiptID(w http.ResponseWriter, r *http.Request) (receipt.ID, bool) {
	id, ok := httpanswer.PathID(w, r, "receiptId")
	return receipt.ID(id), ok
}

// handleRecordReceipt is POST /orders/receipts: 201 {id, number}. The method is a hand method (order_transfer is the
// cancel settlement's: 422 errors.method not_allowed; a cheque is the register's: 422 cheque_payment_use_register). The
// scope probes run first: the order a token receipt names (404 order_not_found), the customer (404 lead_not_found), then
// the bills it is applied to (404 credit_target_not_found on the line); the date and the rest after them.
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
		c := creditWrite{op: "record receipt", date: "received_on"}
		if !requireCreditDocumentsInScope(w, log, r, a, query.CreditDocumentsScopeQuery{TenantID: tid, Lines: lines}, c) {
			return
		}
		receivedOn, ok := requiredDate(w, "received_on", req.ReceivedOn)
		if !ok {
			return
		}
		res, err := a.Commands.RecordReceipt.Handle(r.Context(), command.RecordReceiptCommand{
			TenantID: tid, By: actor, Author: creditapplication.Author{MembershipID: by, OperatorPersonID: operator}, CustomerLeadID: lead,
			AmountPaise: req.AmountPaise, Method: req.Method, Reference: req.Reference, Notes: req.Notes, ReceivedOn: receivedOn,
			Applications: lines, OrderID: orderID,
		})
		if err != nil {
			mapCreditWrite(w, log, r, c, err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, CreatedNumberResponse{ID: res.ReceiptID.String(), Number: res.Number})
	})
}

// The receipts list's query vocabulary (ADR 0089): the derived statuses a receipt really has, the methods one is recorded
// with, and the shortest and longest search.
var (
	// receiptStatuses are the values of the status filter. cancelled: kept with its number, its money no longer counts;
	// pending and held: a token receipt the order has not taken yet, or has taken; applied: nothing left on account (set
	// against bills, applied to the order's invoice, or paid back); unapplied: all of it still on account; partly_applied:
	// some used and some left.
	receiptStatuses = []string{"cancelled", "pending", "held", "applied", "unapplied", "partly_applied"}
	// receiptMethods are the methods a receipt has: a cheque goes through the register, never a receipt.
	receiptMethods = []string{"upi", "neft", "rtgs", "imps", "cash", "card_offline", "order_transfer"}
)

const (
	receiptSearchMin = 2
	receiptSearchMax = 100
)

// parseReceiptsQuery reads the receipts list's query through its registered spec; a refusal is answered (400) and false.
func parseReceiptsQuery(w http.ResponseWriter, log *slog.Logger, r *http.Request, tid tenancy.ID) (query.ListReceiptsPageQuery, bool) {
	q := r.URL.Query()
	fail := func(err error) (query.ListReceiptsPageQuery, bool) {
		if !httpanswer.ListQueryProblem(w, err) {
			internal(w, log, r, "list receipts: query", err)
		}
		return query.ListReceiptsPageQuery{}, false
	}
	opt, err := receiptsSpec.ParseSortQuery(q)
	if err != nil {
		return fail(err)
	}
	cursor, err := pagination.DecodeFor(q.Get("cursor"), query.ReceiptsCursorBind(tid), opt.Sort.String(), opt.Kind)
	if err != nil {
		return fail(err)
	}
	size, ok := httpanswer.PageSize(w, q.Get("page_size"))
	if !ok {
		return query.ListReceiptsPageQuery{}, false
	}
	lead, ok := httpanswer.QueryID(w, "customer_lead_id", q.Get("customer_lead_id"))
	if !ok {
		return query.ListReceiptsPageQuery{}, false
	}
	orderID, ok := httpanswer.QueryID(w, "order_id", q.Get("order_id"))
	if !ok {
		return query.ListReceiptsPageQuery{}, false
	}
	statuses, err := receiptsSpec.Multi(q, "status", func(v string) bool { return slices.Contains(receiptStatuses, v) })
	if err != nil {
		return fail(err)
	}
	methods, err := receiptsSpec.Multi(q, "method", func(v string) bool { return slices.Contains(receiptMethods, v) })
	if err != nil {
		return fail(err)
	}
	received, err := receiptsSpec.ParseDateRange(q, "received")
	if err != nil {
		return fail(err)
	}
	search, err := receiptsSpec.PrefixQuery(q, "q", receiptSearchMin, receiptSearchMax)
	if err != nil {
		return fail(err)
	}
	return query.ListReceiptsPageQuery{Sort: opt.Sort, Cursor: cursor, PageSize: size, CustomerLeadID: lead, OrderID: orderID,
		Statuses: statuses, Methods: methods, ReceivedFrom: received.From, ReceivedTo: received.To, Search: search}, true
}

// handleListReceipts is GET /orders/receipts?sort=&status=&method=&received_from=&received_to=&q=&customer_lead_id=&order_id=&
// cursor=&page_size= (ADR 0089): in the sort's order (the receipt's date, newest first, by default), in the caller's lead
// scope.
func handleListReceipts(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lq, ok := receiptsListRequest(w, r, log, a)
		if !ok {
			return
		}
		page, err := a.Queries.ListReceipts.Handle(r.Context(), lq)
		if err != nil {
			if errors.Is(err, query.ErrCustomerSearchTooBroad) {
				httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeCustomerQueryTooBroad, "that name matches too many customers: type more of it")
				return
			}
			if !httpanswer.ListQueryProblem(w, err) {
				internal(w, log, r, "list receipts", err)
			}
			return
		}
		out := ListReceiptsResponse{Items: make([]ReceiptRowDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor, Sort: lq.Sort.String()}
		for _, v := range page.Items {
			out.Items = append(out.Items, receiptRowToDto(v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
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
func readReceiptDto(ctx context.Context, a app.Application, tid tenancy.ID, id receipt.ID) (ReceiptDto, error) {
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
func answerReceipt(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenancy.ID, id receipt.ID, c creditWrite, err error) {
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
		if !requireReceiptInScope(w, log, r, a, tid, id, "cancel receipt") {
			return
		}
		refund, ok := refundInstruction(w, req.Refund)
		if !ok {
			return
		}
		err := a.Commands.CancelReceipt.Handle(r.Context(), command.CancelReceiptCommand{
			TenantID: tid, By: actor, Author: creditapplication.Author{MembershipID: by, OperatorPersonID: operator}, ReceiptID: id,
			Reason: req.Reason, Order: receipt.OrderChoice(req.Order), Money: order.MoneyChoice(req.Money), Refund: refund,
			CanRefund: true, // the route's gate is orders.payments.record, the right a refund needs
		})
		answerReceipt(w, log, r, a, tid, id, creditWrite{op: "cancel receipt", date: "refund.refunded_on"}, err)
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
		if !requireReceiptInScope(w, log, r, a, tid, id, "refund advance") {
			return
		}
		refundedOn, ok := requiredDate(w, "refunded_on", req.RefundedOn)
		if !ok {
			return
		}
		res, err := a.Commands.RefundAdvance.Handle(r.Context(), command.RefundAdvanceCommand{
			TenantID: tid, Author: creditapplication.Author{MembershipID: by, OperatorPersonID: operator}, ReceiptID: id,
			AmountPaise: req.AmountPaise, Method: req.Method, Reference: req.Reference, Notes: req.Notes, RefundedOn: refundedOn,
		})
		if err != nil {
			mapCreditWrite(w, log, r, creditWrite{op: "refund advance", date: "refunded_on"}, err)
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
		raw, ok := httpanswer.PathID(w, r, "advanceRefundId")
		if !ok {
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
		answerReceipt(w, log, r, a, tid, receiptID, creditWrite{op: "reverse advance refund"}, err)
	})
}

func receiptRowToDto(v query.ReceiptRowView) ReceiptRowDto {
	return ReceiptRowDto{ID: v.ID, Number: v.Number, CustomerLeadID: v.CustomerLeadID, CustomerName: v.CustomerName, AmountPaise: v.AmountPaise,
		OnAccountPaise: v.OnAccountPaise, RefundedPaise: v.RefundedPaise, Method: v.Method, Reference: v.Reference,
		ReceivedOn: v.ReceivedOn.Format(dateLayout), OrderID: v.OrderID, OrderNumber: v.OrderNumber, Earmark: v.Earmark, EarmarkReason: v.EarmarkReason,
		CancelledAt: v.CancelledAt, Stalled: v.Stalled, Version: v.Version}
}

func receiptToDto(v query.ReceiptView) ReceiptDto {
	out := ReceiptDto{ReceiptRowDto: receiptRowToDto(v.ReceiptRowView), Notes: v.Notes, CancelReason: v.CancelReason,
		CancelledByMembershipID: v.CancelledByMembershipID, CancelledBySupport: v.CancelledByOperatorPersonID != "",
		CreatedByMembershipID: v.CreatedByMembershipID, CreatedBySupport: v.CreatedByOperatorPersonID != "",
		CreatedAt: v.CreatedAt, FromOrderID: v.FromOrderID, FromOrderNumber: v.FromOrderNumber,
		Refunds: make([]AdvanceRefundDto, 0, len(v.Refunds)), Cancel: receiptCancelDto(v.Cancel)}
	if e := v.OrderEffect; e != nil {
		out.OrderEffect = &OrderEffectDto{Status: e.Status, Reason: e.Reason, OrderState: e.OrderState}
		if d := e.Dismissal; d != nil {
			out.OrderEffect.Dismissal = &EffectDismissalDto{DismissedAt: d.At, Reason: d.Reason, DismissedByMembership: d.MembershipID, DismissedBySupport: d.OperatorPerson != ""}
		}
	}
	for _, f := range v.Refunds {
		out.Refunds = append(out.Refunds, AdvanceRefundDto{ID: f.ID, Number: f.Number, AmountPaise: f.AmountPaise, Method: f.Method,
			Reference: f.Reference, RefundedOn: f.RefundedOn.Format(dateLayout), ReversesID: f.ReversesID, ReversedByID: f.ReversedByID,
			Reason: f.Reason})
	}
	return out
}

// receiptCancelDto is the receipt read's cancel offer; the refusal answers with the code the cancel itself answers.
func receiptCancelDto(v query.ReceiptCancelView) ReceiptCancelDto {
	out := ReceiptCancelDto{OrderChoices: append(make([]string, 0, len(v.OrderChoices)), v.OrderChoices...), Money: heldMoneyDto(v.Money)}
	if v.Refusal != nil {
		out.Refusal = refusalCode(v.Refusal)
	}
	return out
}

// refusalCode is the code a refusal answers with ([creditRefusals]).
func refusalCode(err error) string {
	if f, ok := creditRefusalFor(err); ok {
		return f.code
	}
	return errCodeValidation
}

// receiptsListRequest reads the receipts list's parameters and the caller's lead scope; false when it has answered.
func receiptsListRequest(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application) (query.ListReceiptsPageQuery, bool) {
	var none query.ListReceiptsPageQuery
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return none, false
	}
	lq, ok := parseReceiptsQuery(w, log, r, tid)
	if !ok {
		return none, false
	}
	scope, err := orderScope(r.Context(), a)
	if err != nil {
		internal(w, log, r, "list receipts: scope", err)
		return none, false
	}
	lq.TenantID, lq.Scope = tid, scope
	return lq, true
}
