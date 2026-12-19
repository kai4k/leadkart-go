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
}

// creditRefusals is searched in order with errors.Is, after the refusals with a body of their own ([mapCreditWrite]).
// The settlement vocabulary is plan 1's (settlement.Code*), with the statuses of the Global Constraints.
var creditRefusals = []creditRefusal{
	{receipt.ErrNotFound, http.StatusNotFound, errCodeReceiptNotFound},
	{command.ErrNothingPending, http.StatusConflict, errCodeNotPending},
	{receipt.ErrNotPending, http.StatusConflict, errCodeNotPending},
	{advancerefund.ErrNotFound, http.StatusNotFound, errCodeAdvanceRefundNotFound},
	{order.ErrNotFound, http.StatusNotFound, errCodeOrderNotFound},
	{command.ErrRefundNotPermitted, http.StatusForbidden, errCodeNotPermitted},
	{receipt.ErrDuplicateReference, http.StatusConflict, errCodePaymentConflict},
	{payment.ErrAlreadyExistsForExternalReference, http.StatusConflict, errCodePaymentConflict},
	{receipt.ErrAlreadyCancelled, http.StatusConflict, settlement.CodeAlreadyCancelled},
	{receipt.ErrEarmarkPending, http.StatusConflict, errCodeReceiptTokenPending},
	{receipt.ErrRefunded, http.StatusConflict, errCodeReceiptRefunded},
	{receipt.ErrTransferNotReturned, http.StatusConflict, errCodeOrderTransferNotReturned},
	{order.ErrNotAwaitingToken, http.StatusConflict, errCodeOrderNotAwaitingToken},
	{order.ErrCancelled, http.StatusConflict, errCodeOrderNotAwaitingToken},
	{command.ErrOrderChoiceNotAllowed, http.StatusConflict, errCodeOrderChoiceNotAllowed},
	{receivable.ErrOpening, http.StatusConflict, errCodeReceivableOpening},
	{creditapplication.ErrExceedsCredit, http.StatusConflict, settlement.CodeExceedsCredit},
	{creditapplication.ErrExceedsOutstanding, http.StatusConflict, settlement.CodeExceedsOutstanding},
	{creditapplication.ErrTargetNotOpen, http.StatusConflict, settlement.CodeTargetNotOpen},
	{creditapplication.ErrOrderSettling, http.StatusConflict, errCodeOrderSettling},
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
		httpanswer.WriteProblem(w, f.status, f.code, err.Error())
		return
	}
	if httpanswer.WriteInputRefusal(w, err) {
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
