package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/completenesshttp"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
)

const (
	errCodeInvalidOpeningReceivableID = "invalid_opening_receivable_id"
	errCodeOpeningReceivableNotFound  = "opening_receivable_not_found"
	// errCodeBillNumberTaken: a filled number is the customer's bill of that date already (409, per field).
	errCodeBillNumberTaken = "bill_number_taken"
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
	return OpeningReceivableDto{
		ID: v.ID, CustomerLeadID: v.CustomerLeadID, CustomerName: v.CustomerName, CustomerPhoneE164: v.CustomerPhoneE164,
		Kind: v.Kind, Number: v.Number, BillDate: v.BillDate.Format(dateLayout), DueOn: v.DueOn.Format(dateLayout),
		TermsDays: v.TermsDays, BillAmountPaise: v.BillAmountPaise, OpenPaise: v.OpenPaise, ReceivedPaise: v.ReceivedPaise,
		AppliedInPaise: v.CreditAppliedPaise, AppliedOutPaise: v.AppliedOutPaise, OutstandingPaise: v.OutstandingPaise, Status: string(v.Status),
		DaysPastDue: v.DaysPastDue, Bucket: string(v.Bucket), ImportID: v.ImportID, CreatedAt: v.CreatedAt,
		MissingFields: completeness.GapsOf(completeness.KindOpeningReceivable, v.MissingFields),
	}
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

// handleFillOpeningReceivable is PATCH /api/v1/orders/opening-receivables/{id}: the number of a bill imported
// without one, filled once (lane OA round 1; fill-only: the same number again changes nothing). It answers
// the opening receivable as its GET to a caller who may read it (orders.payments.read and the customer in
// their lead scope), 204 to one who may not (ADR 0074). 404 unknown; 409 bill_number_taken (the customer's
// bill of that date holds the number); 422 validation_failed (empty, too long, not a bill) and
// field_already_set (a number already set is the old books' history).
func handleFillOpeningReceivable(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		id, ok := parseOpeningReceivableID(w, r)
		if !ok {
			return
		}
		var req FillOpeningReceivableRequest
		if !decode(w, r, &req) {
			return
		}
		if req.BillNumber == nil || strings.TrimSpace(*req.BillNumber) == "" {
			httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeValidation, map[string][]string{openingreceivable.FieldBillNumber: {"required"}})
			return
		}
		err := a.Commands.FillOpeningReceivableNumber.Handle(r.Context(), command.FillOpeningReceivableNumberCommand{
			TenantID: tid, OpeningReceivableID: id, Number: *req.BillNumber,
		})
		httpanswer.Answer(w, r, httpanswer.Mutation[OpeningReceivableDto]{
			Log: log, What: "read opening receivable after fill", Status: http.StatusOK, Err: err,
			MapErr: func(w http.ResponseWriter, err error) { writeFillNumberRefusal(w, r, log, err) },
			MayRead: func(ctx context.Context) bool {
				return authn.Satisfies(ctx, permission.IdentityPermissions.Orders.Payments.Read)
			},
			Read: func(ctx context.Context) (OpeningReceivableDto, error) {
				scope, err := orderScope(ctx, a)
				if err != nil {
					return OpeningReceivableDto{}, err
				}
				v, err := a.Queries.GetOpeningReceivable.Handle(ctx, query.GetOpeningReceivableQuery{TenantID: tid, ID: id, Scope: scope})
				if err != nil {
					return OpeningReceivableDto{}, err
				}
				return openingReceivableToDto(v), nil
			},
			Hidden:    func(err error) bool { return errors.Is(err, openingreceivable.ErrNotFound) },
			WriteJSON: httpanswer.WriteJSON,
		})
	})
}

// writeFillNumberRefusal answers a refused fill of an opening bill's number.
func writeFillNumberRefusal(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	field := openingreceivable.FieldBillNumber
	switch {
	case completenesshttp.WriteAlreadySet(w, err, nil):
	case errors.Is(err, openingreceivable.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeOpeningReceivableNotFound, "")
	case errors.Is(err, openingreceivable.ErrDuplicate):
		httpanswer.WriteFieldProblem(w, http.StatusConflict, errCodeBillNumberTaken,
			"the customer's bill of that date has this number", map[string][]string{field: {errCodeBillNumberTaken}})
	case errors.Is(err, openingreceivable.ErrNotABill):
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeValidation, map[string][]string{field: {"not_a_bill"}})
	case errors.Is(err, openingreceivable.ErrInvalid):
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeValidation, map[string][]string{field: {"invalid"}})
	default:
		internal(w, log, r, "fill opening receivable number", err)
	}
}
