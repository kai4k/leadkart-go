package ports

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

// The refusals of the credit writes (apply credit plan 2 Task 13): receipts, credit applications, advance refunds and
// their reversals, mapped to one answer each by [mapCreditWrite].

// creditRefusal is one typed refusal of the credit writes and its answer.
type creditRefusal struct {
	target error
	status int
	code   string
	// detail is the whole text the client reads: the error chain carries layer prefixes and driver text.
	detail string
	errs   map[string][]string // the field the form marks, if any
}

// creditRefusals is searched in order with errors.Is, after the refusals with a body of their own ([mapCreditWrite]).
// The settlement vocabulary is plan 1's (settlement.Code*), with the statuses of the Global Constraints.
var creditRefusals = []creditRefusal{
	{target: receipt.ErrNotFound, status: http.StatusNotFound, code: errCodeReceiptNotFound, detail: "the receipt was not found"},
	{target: command.ErrNothingPending, status: http.StatusConflict, code: errCodeNotPending, detail: "nothing is pending"},
	{target: receipt.ErrNotPending, status: http.StatusConflict, code: errCodeNotPending, detail: "the receipt is not pending"},
	{target: advancerefund.ErrNotFound, status: http.StatusNotFound, code: errCodeAdvanceRefundNotFound, detail: "the advance refund was not found"},
	{target: order.ErrNotFound, status: http.StatusNotFound, code: errCodeOrderNotFound, detail: "the order was not found"},
	{target: command.ErrRefundNotPermitted, status: http.StatusForbidden, code: errCodeNotPermitted, detail: "a refund needs the right to record payments"},
	{target: receipt.ErrDuplicateReference, status: http.StatusConflict, code: errCodePaymentConflict, detail: "a receipt with this reference is already recorded", errs: map[string][]string{"reference": {"duplicate"}}},
	{target: payment.ErrAlreadyExistsForExternalReference, status: http.StatusConflict, code: errCodePaymentConflict, detail: "another payment already has this reference"},
	{target: receipt.ErrAlreadyCancelled, status: http.StatusConflict, code: settlement.CodeAlreadyCancelled, detail: "the receipt is already cancelled"},
	{target: receipt.ErrEarmarkPending, status: http.StatusConflict, code: errCodeReceiptTokenPending, detail: "the receipt is still pending for its order"},
	{target: receipt.ErrRefunded, status: http.StatusConflict, code: errCodeReceiptRefunded, detail: "the receipt has been refunded"},
	{target: receipt.ErrTransferNotReturned, status: http.StatusConflict, code: errCodeOrderTransferNotReturned, detail: "no cheque of the transferred order has come back since its settlement"},
	{target: order.ErrNotAwaitingToken, status: http.StatusConflict, code: errCodeOrderNotAwaitingToken, detail: "the order is not awaiting a token"},
	{target: order.ErrCancelled, status: http.StatusConflict, code: errCodeOrderNotAwaitingToken, detail: "the order is cancelled"},
	{target: command.ErrOrderChoiceNotAllowed, status: http.StatusConflict, code: errCodeOrderChoiceNotAllowed, detail: "the order does not offer this choice"},
	{target: receivable.ErrOpening, status: http.StatusConflict, code: errCodeReceivableOpening, detail: "the invoice is still opening; try again shortly"},
	{target: creditapplication.ErrExceedsCredit, status: http.StatusConflict, code: settlement.CodeExceedsCredit, detail: "the amount is more than the credit available"},
	{target: creditapplication.ErrExceedsOutstanding, status: http.StatusConflict, code: settlement.CodeExceedsOutstanding, detail: "the amount is more than what is outstanding"},
	{target: creditapplication.ErrTargetNotOpen, status: http.StatusConflict, code: settlement.CodeTargetNotOpen, detail: "the document to apply to is not open"},
	{target: creditapplication.ErrOrderSettling, status: http.StatusConflict, code: errCodeOrderSettling, detail: "the order is cancelled and still being settled; try again shortly"},
	{target: creditapplication.ErrSourceNotCredit, status: http.StatusConflict, code: settlement.CodeSourceNotCredit, detail: "the source holds no credit"},
	{target: creditapplication.ErrAlreadyReversed, status: http.StatusConflict, code: settlement.CodeAlreadyReversed, detail: "the application is already reversed"},
	{target: advancerefund.ErrAlreadyReversed, status: http.StatusConflict, code: settlement.CodeAlreadyReversed, detail: "the advance refund is already reversed"},
	{target: creditapplication.ErrNotReversible, status: http.StatusConflict, code: settlement.CodeReversalNotReversible, detail: "a reversal cannot be reversed"},
	{target: advancerefund.ErrNotReversible, status: http.StatusConflict, code: settlement.CodeReversalNotReversible, detail: "a reversal cannot be reversed"},
	{target: payment.ErrNotFound, status: http.StatusNotFound, code: errCodePaymentNotFound, detail: "the payment was not found"},
	{target: payment.ErrAlreadyReversed, status: http.StatusConflict, code: settlement.CodeAlreadyReversed, detail: "the payment is already reversed"},
	{target: payment.ErrNotReversible, status: http.StatusConflict, code: settlement.CodeReversalNotReversible, detail: "only a refund is reversed here"},
	{target: creditapplication.ErrNotSameParty, status: http.StatusUnprocessableEntity, code: settlement.CodeNotSameParty, detail: "the two documents belong to different customers"},
	{target: creditapplication.ErrAppliedBeforeDocument, status: http.StatusUnprocessableEntity, code: settlement.CodeAppliedBeforeDocument, detail: "the application is dated before the document"},
	{target: receipt.ErrChequeUseRegister, status: http.StatusUnprocessableEntity, code: errCodeChequeUseRegister, detail: "a cheque is logged in the cheque register"},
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

// creditWrite names what a credit write's refusals refer to: the 404 code of a credit application or source that is not
// there (creditapplication.ErrNotFound: credit_application_not_found on a reversal, credit_source_not_found on an apply;
// "" on a write that never names one, where it is an untyped fault), and the date field a day after the business day is
// (date_in_future).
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
// application or source that is not there (404); then [creditRefusals]; a refused input
// ([httpanswer.WriteInputRefusal]: a text past its limit its own code, a field refusal 422 validation_failed
// errors[field] = [code]); an aggregate's invalid input (422 validation_failed). Anything else is logged and answers 500.
func mapCreditWrite(w http.ResponseWriter, log *slog.Logger, r *http.Request, c creditWrite, err error) {
	switch {
	case writeBelowAdvance(w, err):
	case writeCreditLineRefusal(w, err):
	case mapCancelMoney(w, err):
		// a field (errors[field]), cheques in hand for the order, a refund without the right
	case errors.Is(err, receipt.ErrTransferBySettlementOnly):
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeValidation, map[string][]string{"method": {"not_allowed"}})
	case errors.Is(err, receipt.ErrEarmarkTakesNoApplications):
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeValidation, map[string][]string{"applications": {"not_allowed"}})
	case errors.Is(err, command.ErrFutureDate):
		httpanswer.WriteFieldProblem(w, http.StatusUnprocessableEntity, errCodeDateInFuture, err.Error(), map[string][]string{c.date: {errCodeDateInFuture}})
	case c.notFound != "" && errors.Is(err, creditapplication.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, c.notFound, "")
	default:
		mapCreditSentinel(w, log, r, c.op, err)
	}
}

// writeBelowAdvance answers a token below the advance its order owes (422 validation_failed on amount_paise, with the
// amount due) and reports whether err was that.
func writeBelowAdvance(w http.ResponseWriter, err error) bool {
	below, ok := errors.AsType[*receipt.BelowAdvanceError](err)
	if !ok {
		return false
	}
	p := httpanswer.NewProblem(http.StatusUnprocessableEntity, errCodeValidation, httpanswer.MessageFieldsInvalid)
	p.Errors = map[string][]string{"amount_paise": {errCodeBelowAdvance}}
	httpanswer.WriteJSON(w, p.Status, BelowAdvanceProblem{Problem: p, RequiredPaise: below.RequiredPaise})
	return true
}

// mapCreditSentinel is the tail of [mapCreditWrite]: the table, a refused input ([httpanswer.WriteInputRefusal]),
// an invalid input, else 500.
func mapCreditSentinel(w http.ResponseWriter, log *slog.Logger, r *http.Request, op string, err error) {
	if f, ok := creditRefusalFor(err); ok {
		httpanswer.WriteFieldProblem(w, f.status, f.code, f.detail, f.errs)
		return
	}
	if httpanswer.WriteInputRefusal(w, err) {
		return
	}
	for _, invalid := range []error{receipt.ErrInvalid, creditapplication.ErrInvalid, advancerefund.ErrInvalid, order.ErrInvalid, payment.ErrInvalid} {
		if errors.Is(err, invalid) {
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeValidation, "the request is not valid")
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
	status, code, detail := http.StatusNotFound, errCodeCreditTargetNotFound, "the document to apply to was not found"
	if !errors.Is(le.Err, creditapplication.ErrNotFound) {
		f, known := creditRefusalFor(le.Err)
		if !known {
			return false
		}
		status, code, detail = f.status, f.code, f.detail
	}
	httpanswer.WriteFieldProblem(w, status, code, detail, map[string][]string{fmt.Sprintf("applications[%d].%s", le.Index, le.Field): {code}})
	return true
}
