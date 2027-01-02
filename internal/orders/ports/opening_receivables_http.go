package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/completenesshttp"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
)

const (
	errCodeInvalidOpeningReceivableID = "invalid_opening_receivable_id"
	errCodeOpeningReceivableNotFound  = "opening_receivable_not_found"
	// errCodeBillNumberTaken: a filled number is the customer's bill of that date already (409, per field).
	errCodeBillNumberTaken = "bill_number_taken"
	// errCodeOpeningReceivableSettled: money has moved on the entry, so it cannot be cancelled (409).
	errCodeOpeningReceivableSettled = "opening_receivable_settled"
	// errCodeOpeningReceivableCancelled: the entry was cancelled; it takes no change (409).
	errCodeOpeningReceivableCancelled = "opening_receivable_cancelled"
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
	notes := make([]CreditNoteDto, 0, len(v.CreditNotes))
	for _, n := range v.CreditNotes {
		notes = append(notes, creditNoteToDto(n))
	}
	var cancelledAt *time.Time
	if !v.CancelledAt.IsZero() {
		cancelledAt = &v.CancelledAt
	}
	return OpeningReceivableDto{
		CancelledAt: cancelledAt, CancelReason: v.CancelReason,
		CreditNotes: notes,
		ID:          v.ID, CustomerLeadID: v.CustomerLeadID, CustomerName: v.CustomerName, CustomerPhoneE164: v.CustomerPhoneE164,
		Kind: v.Kind, Number: v.Number, BillDate: v.BillDate.Format(dateLayout), DueOn: v.DueOn.Format(dateLayout),
		TermsDays: v.TermsDays, BillAmountPaise: v.BillAmountPaise, OpenPaise: v.OpenPaise,
		AppliedInPaise: v.AppliedInPaise, AppliedOutPaise: v.AppliedOutPaise, OutstandingPaise: v.OutstandingPaise, Status: string(v.Status),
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
			Read:      func(ctx context.Context) (OpeningReceivableDto, error) { return readOpeningReceivable(ctx, a, tid, id) },
			Hidden:    func(err error) bool { return errors.Is(err, openingreceivable.ErrNotFound) },
			WriteJSON: httpanswer.WriteJSON,
		})
	})
}

func readOpeningReceivable(ctx context.Context, a app.Application, tid tenancy.ID, id openingreceivable.ID) (OpeningReceivableDto, error) {
	scope, err := orderScope(ctx, a)
	if err != nil {
		return OpeningReceivableDto{}, err
	}
	v, err := a.Queries.GetOpeningReceivable.Handle(ctx, query.GetOpeningReceivableQuery{TenantID: tid, ID: id, Scope: scope})
	if err != nil {
		return OpeningReceivableDto{}, err
	}
	return openingReceivableToDto(v), nil
}

// handleCancelOpeningReceivable is POST /api/v1/orders/opening-receivables/{id}/cancellations: cancels an entry
// imported wrong, so the right one can be imported; a repeat changes nothing. It answers the entry as its GET to a
// caller who may read it (orders.payments.read), else 204 (ADR 0074). 404 unknown; 409 opening_receivable_settled
// (money has moved on it); 422 a refused reason.
func handleCancelOpeningReceivable(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		by, operator, ok := creditAuthor(w, r)
		if !ok {
			return
		}
		id, ok := parseOpeningReceivableID(w, r)
		if !ok {
			return
		}
		var req ReasonRequest
		if !decode(w, r, &req) {
			return
		}
		err := a.Commands.CancelOpeningReceivable.Handle(r.Context(), command.CancelOpeningReceivableCommand{
			TenantID: tid, OpeningReceivableID: id, Reason: req.Reason, Author: creditapplication.Author{MembershipID: by, OperatorPersonID: operator},
		})
		httpanswer.Answer(w, r, httpanswer.Mutation[OpeningReceivableDto]{
			Log: log, What: "read opening receivable after cancel", Status: http.StatusOK, Err: err,
			MapErr: func(w http.ResponseWriter, err error) { writeCancelOpeningRefusal(w, r, log, err) },
			MayRead: func(ctx context.Context) bool {
				return authn.Satisfies(ctx, permission.IdentityPermissions.Orders.Payments.Read)
			},
			Read:      func(ctx context.Context) (OpeningReceivableDto, error) { return readOpeningReceivable(ctx, a, tid, id) },
			Hidden:    func(err error) bool { return errors.Is(err, openingreceivable.ErrNotFound) },
			WriteJSON: httpanswer.WriteJSON,
		})
	})
}

// writeCancelOpeningRefusal answers a refused cancel of an opening receivable.
func writeCancelOpeningRefusal(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	switch {
	case errors.Is(err, openingreceivable.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeOpeningReceivableNotFound, "")
	case errors.Is(err, openingreceivable.ErrSettled):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeOpeningReceivableSettled, openingreceivable.ErrSettled.Error())
	case errors.Is(err, textlimit.ErrInvalid):
		te, _ := textlimit.Of(err)
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, te.Code(), te.Error())
	case errors.Is(err, openingreceivable.ErrInvalid):
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeValidation, map[string][]string{"reason": {"required"}})
	default:
		internal(w, log, r, "cancel opening receivable", err)
	}
}

// writeFillNumberRefusal answers a refused fill of an opening bill's number.
func writeFillNumberRefusal(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	field := openingreceivable.FieldBillNumber
	switch {
	case completenesshttp.WriteAlreadySet(w, err, nil):
	case errors.Is(err, openingreceivable.ErrCancelled):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeOpeningReceivableCancelled, openingreceivable.ErrCancelled.Error())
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

// handleMintOpeningCreditNote is POST /api/v1/orders/opening-receivables/{id}/credit-notes: goods billed before the
// books began here come back. The bill must be in the caller's lead scope (404 opening_receivable_not_found).
func handleMintOpeningCreditNote(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		id, ok := parseOpeningReceivableID(w, r)
		if !ok {
			return
		}
		var req MintOpeningCreditNoteRequest
		if !decode(w, r, &req) {
			return
		}
		lines := make([]command.OpeningReturnLine, len(req.Lines))
		for i, l := range req.Lines {
			productID, ok := canonicalBodyID(w, "product_id", l.ProductID)
			if !ok {
				return
			}
			batchID, ok := canonicalBodyID(w, "batch_id", l.BatchID)
			if !ok {
				return
			}
			rate := int32(-1) // a missing rate is refused like any other non-slab: nil (0%) is a real rate
			if l.GSTRateBps != nil {
				rate = *l.GSTRateBps
			}
			lines[i] = command.OpeningReturnLine{
				ProductID: productID, UnitTaxablePaise: l.UnitTaxablePaise, GSTRateBps: rate,
				Return: creditnote.Return{BatchID: batchID, Qty: l.Qty, Condition: creditnote.Condition(l.Condition), Free: l.Free},
			}
		}
		scope, err := orderScope(r.Context(), a)
		if err != nil {
			internal(w, log, r, "mint opening credit note: scope", err)
			return
		}
		_, err = a.Queries.GetOpeningReceivable.Handle(r.Context(), query.GetOpeningReceivableQuery{TenantID: tid, ID: id, Scope: scope})
		if err == nil {
			var res command.MintCreditNoteResult
			res, err = a.Commands.MintOpeningCreditNote.Handle(r.Context(), command.MintOpeningCreditNoteCommand{
				TenantID: tid, OpeningReceivableID: id, Reason: req.Reason, Lines: lines, IssuedByMembership: actor,
			})
			if err == nil {
				httpanswer.WriteJSON(w, http.StatusCreated, MintCreditNoteResponse{CreditNoteID: res.CreditNoteID.String(), NumberDisplay: res.NumberDisplay})
				return
			}
		}
		writeOpeningCreditNoteRefusal(w, r, log, err)
	})
}

func writeOpeningCreditNoteRefusal(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	switch {
	case writeNoteLineRefusal(w, err), writeSeriesFull(w, err), completenesshttp.WriteProblem(w, err):
	case errors.Is(err, openingreceivable.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeOpeningReceivableNotFound, "")
	case errors.Is(err, openingreceivable.ErrCancelled):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeOpeningReceivableCancelled, openingreceivable.ErrCancelled.Error())
	case errors.Is(err, command.ErrOpeningNotBill):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeOpeningNotBill, err.Error())
	case errors.Is(err, command.ErrOpeningNumberMissing):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeOpeningNumberMissing, err.Error())
	case errors.Is(err, creditnote.ErrExceedsInvoice):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeCreditNoteExceedsInvoice, err.Error())
	case errors.Is(err, creditnote.ErrTooManyCreditNotes):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeCreditNoteLimitReached, err.Error())
	case errors.Is(err, textlimit.ErrInvalid):
		te, _ := textlimit.Of(err)
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, te.Code(), te.Error())
	case errors.Is(err, creditnote.ErrInvalid):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeCreditNoteInvalid, err.Error())
	default:
		internal(w, log, r, "mint opening credit note", err)
	}
}
