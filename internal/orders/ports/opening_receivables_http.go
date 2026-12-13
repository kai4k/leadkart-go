package ports

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
)

const (
	errCodeInvalidOpeningReceivableID = "invalid_opening_receivable_id"
	errCodeOpeningReceivableNotFound  = "opening_receivable_not_found"
	// errCodeOnAccountNotPayable: a payment names an on-account receipt, a credit no payment is allocated to (409).
	errCodeOnAccountNotPayable = "on_account_not_payable"
)

func parseOpeningReceivableID(w http.ResponseWriter, r *http.Request) (openingreceivable.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("openingReceivableId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidOpeningReceivableID, "openingReceivableId must be a UUID")
		return "", false
	}
	return openingreceivable.ID(id), true
}

func openingReceivableToDto(v query.OpeningReceivableView) OpeningReceivableDto {
	out := OpeningReceivableDto{
		ID: v.ID, CustomerLeadID: v.CustomerLeadID, CustomerName: v.CustomerName, CustomerPhoneE164: v.CustomerPhoneE164,
		Kind: v.Kind, Number: v.Number, BillDate: v.BillDate.Format(dateLayout), DueOn: v.DueOn.Format(dateLayout),
		TermsDays: v.TermsDays, BillAmountPaise: v.BillAmountPaise, OpenPaise: v.OpenPaise, ReceivedPaise: v.ReceivedPaise,
		CreditAppliedPaise: v.CreditAppliedPaise, OutstandingPaise: v.OutstandingPaise, Status: string(v.Status),
		DaysPastDue: v.DaysPastDue, Bucket: string(v.Bucket), ImportID: v.ImportID, CreatedAt: v.CreatedAt,
		Payments: make([]PaymentDto, 0, len(v.Payments)),
	}
	for _, p := range v.Payments {
		out.Payments = append(out.Payments, paymentToDto(p))
	}
	return out
}

func handleGetOpeningReceivable(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		id, ok := parseOpeningReceivableID(w, r)
		if !ok {
			return
		}
		scope, err := orderScope(r.Context(), a)
		if err != nil {
			internal(w, log, r, "get opening receivable: scope", err)
			return
		}
		v, err := a.Queries.GetOpeningReceivable.Handle(r.Context(), query.GetOpeningReceivableQuery{TenantID: tid, ID: id, Scope: scope})
		switch {
		case err == nil:
			httpanswer.WriteJSON(w, http.StatusOK, openingReceivableToDto(v))
		case errors.Is(err, openingreceivable.ErrNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeOpeningReceivableNotFound, "")
		default:
			internal(w, log, r, "get opening receivable", err)
		}
	})
}

// handleRecordOpeningPayment records a receipt (or a refund) against an opening receivable: the
// opening's customer must be in the caller's lead scope first (404 otherwise, as for an unknown one).
// 201 {payment_id}, like an order's payment.
func handleRecordOpeningPayment(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		id, ok := parseOpeningReceivableID(w, r)
		if !ok {
			return
		}
		var req RecordPaymentRequest
		if !decode(w, r, &req) {
			return
		}
		scope, err := orderScope(r.Context(), a)
		if err == nil {
			err = a.Queries.GetOpeningReceivable.InScope(r.Context(), query.GetOpeningReceivableQuery{TenantID: tid, ID: id, Scope: scope})
		}
		if err == nil {
			var res command.RecordPaymentResult
			res, err = a.Commands.RecordPayment.Handle(r.Context(), command.RecordPaymentCommand{
				TenantID: tid, OpeningReceivableID: id, Kind: req.Kind, Method: req.Method, AmountPaise: req.AmountPaise,
				ExternalReference: req.ExternalReference, Notes: req.Notes, ReceivedAt: derefTime(req.ReceivedAt), RecordedByMembership: actor,
			})
			if err == nil {
				httpanswer.WriteJSON(w, http.StatusCreated, RecordPaymentResponse{PaymentID: res.PaymentID.String()})
				return
			}
		}
		switch {
		case errors.Is(err, openingreceivable.ErrNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeOpeningReceivableNotFound, "")
		case errors.Is(err, openingreceivable.ErrOnAccount):
			httpanswer.WriteProblem(w, http.StatusConflict, errCodeOnAccountNotPayable,
				"an on-account receipt is a credit on the customer's account: no payment is allocated to it")
		case errors.Is(err, payment.ErrAlreadyExistsForExternalReference):
			httpanswer.WriteProblem(w, http.StatusConflict, errCodePaymentConflict, "")
		case errors.Is(err, textlimit.ErrInvalid):
			te, _ := textlimit.Of(err)
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, te.Code(), te.Error())
		case errors.Is(err, command.ErrTokenPaymentRoute), errors.Is(err, payment.ErrChequeUseRegister):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeValidation,
				"an opening receivable takes a full payment or a refund, never a token or a cheque (ruling 17)")
		case errors.Is(err, payment.ErrInvalid):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeValidation, err.Error())
		default:
			internal(w, log, r, "record opening payment", err)
		}
	})
}
