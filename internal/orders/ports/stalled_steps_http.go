package ports

import (
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipteffect"
)

// The five routes of a step that did not finish (ADR 0086 section 5; AC3b):
//
//	POST orders/{orderId}/cancellations/retry                 the cancelled order asks for its settlement again (orders.manage)
//	POST orders/{orderId}/stock-releases/retry                the order asks Inventory again to release its stock (orders.manage)
//	POST receipts/{receiptId}/retry                          a token receipt asks again for its next step: its order's answer, or its invoice's application (payments.record)
//	POST receipts/{receiptId}/cancellations/retry           a cancelled receipt sends its word to its order again (payments.record, the cancel's)
//	POST receipts/{receiptId}/effect-dismissals {reason}  a failed order step of a receipt cancel is dismissed (payments.record)
//
// Each has the permission of the action it repeats or closes, and answers the resource as its GET (ADR 0074). A retry sends
// the step's own request again, the one the order or the receipt kept, and restarts the stall clock; the handlers behind
// them are idempotent by order and by receipt. Nothing pending is 409 not_pending.

// handleRetryOrderCancellation is POST /orders/orders/{orderId}/cancellations/retry: 200 the order as its GET.
func handleRetryOrderCancellation(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, id, ok := actorTenantOrder(w, r)
		if !ok {
			return
		}
		if !requireOrderInScope(w, log, r, a, tid, id, "retry order cancellation") {
			return
		}
		err := a.Commands.ResendOrderCancellation.Handle(r.Context(), command.ResendOrderCancellationCommand{TenantID: tid, OrderID: id})
		writeOrderResult(w, log, r, a, tid, id, "retry order cancellation", err)
	})
}

// handleRetryTokenReceipt is POST /orders/receipts/{receiptId}/retry: 200 the receipt as its GET.
func handleRetryTokenReceipt(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		id, ok := parseReceiptID(w, r)
		if !ok {
			return
		}
		if !requireReceiptInScope(w, log, r, a, tid, id, "retry token receipt") {
			return
		}
		err := a.Commands.ResendTokenReceipt.Handle(r.Context(), command.ResendTokenReceiptCommand{TenantID: tid, ReceiptID: id, By: actor})
		answerReceipt(w, log, r, a, tid, id, creditWrite{op: "retry token receipt"}, err)
	})
}

// handleDismissReceiptEffect is POST /orders/receipts/{receiptId}/effect-dismissals {reason}: 200 the receipt as its GET,
// its order_effect carrying the dismissal. The reason is 10 to 500 characters (422 errors.reason invalid).
func handleDismissReceiptEffect(log *slog.Logger, a app.Application) http.Handler {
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
		var req DismissOrderEffectRequest
		if !decode(w, r, &req) {
			return
		}
		if !requireReceiptInScope(w, log, r, a, tid, id, "dismiss receipt order effect") {
			return
		}
		if n := utf8.RuneCountInString(strings.TrimSpace(req.Reason)); n < receipteffect.MinDismissReasonChars || n > receipteffect.MaxDismissReasonChars {
			httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeValidation, map[string][]string{"reason": {"invalid"}})
			return
		}
		err := a.Commands.DismissReceiptEffect.Handle(r.Context(), command.DismissReceiptEffectCommand{TenantID: tid, ReceiptID: id,
			Author: creditapplication.Author{MembershipID: by, OperatorPersonID: operator}, Reason: req.Reason})
		answerReceipt(w, log, r, a, tid, id, creditWrite{op: "dismiss receipt order effect"}, err)
	})
}

// handleRetryReceiptCancel is POST /orders/receipts/{receiptId}/cancellations/retry: the cancelled receipt sends its word to
// its order again, from what the cancel kept; 200 the receipt as its GET. Permission: the cancel's (payments.record).
func handleRetryReceiptCancel(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		id, ok := parseReceiptID(w, r)
		if !ok {
			return
		}
		if !requireReceiptInScope(w, log, r, a, tid, id, "retry receipt cancel") {
			return
		}
		err := a.Commands.ResendReceiptCancel.Handle(r.Context(), command.ResendReceiptCancelCommand{TenantID: tid, ReceiptID: id})
		answerReceipt(w, log, r, a, tid, id, creditWrite{op: "retry receipt cancel"}, err)
	})
}

// handleRetryReservation is POST /orders/orders/{orderId}/stock-reservations: a short or unanswered order, or one holding stock that may no longer be
// sold, asks Inventory for its stock again; 200 the order as its GET.
func handleRetryReservation(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, id, ok := actorTenantOrder(w, r)
		if !ok {
			return
		}
		if !requireOrderInScope(w, log, r, a, tid, id, "retry reservation") {
			return
		}
		err := a.Commands.RetryReservation.Handle(r.Context(), command.RetryReservationCommand{TenantID: tid, OrderID: id, By: actor})
		writeOrderResult(w, log, r, a, tid, id, "retry reservation", err)
	})
}

// handleShortageChoice is POST /orders/orders/{orderId}/shortage-choices: refuse, ship what is there or reduce a short order;
// 200 the order as its GET.
func handleShortageChoice(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, id, ok := actorTenantOrder(w, r)
		if !ok {
			return
		}
		if !requireOrderInScope(w, log, r, a, tid, id, "shortage choice") {
			return
		}
		var req ShortageChoiceRequest
		if !decode(w, r, &req) {
			return
		}
		_, err := a.Commands.ApplyShortageChoice.Handle(r.Context(), command.ApplyShortageChoiceCommand{
			TenantID: tid, OrderID: id, Choice: req.Choice, Reason: req.Reason, By: actor,
		})
		writeOrderResult(w, log, r, a, tid, id, "shortage choice", err)
	})
}

// handleRetryStockRelease is POST /orders/orders/{orderId}/stock-releases/retry: 200 the order as its GET.
func handleRetryStockRelease(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, id, ok := actorTenantOrder(w, r)
		if !ok {
			return
		}
		if !requireOrderInScope(w, log, r, a, tid, id, "retry stock release") {
			return
		}
		err := a.Commands.ResendStockRelease.Handle(r.Context(), command.ResendStockReleaseCommand{TenantID: tid, OrderID: id})
		writeOrderResult(w, log, r, a, tid, id, "retry stock release", err)
	})
}
