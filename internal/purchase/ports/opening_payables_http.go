package ports

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/completenesshttp"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
)

// errCodeBillNumberTaken: a filled number is the supplier's bill of that date already (409, per field).
const errCodeBillNumberTaken = "bill_number_taken"

// OpeningPayableDto is one opening payable (GET /purchase/opening-payables/{id}): what the company owed a
// supplier at the cut-over, from the old books: a bill, the ledger difference, or an on-account payment (a
// credit on the supplier's account). missing_fields names a bill imported without its number (bill_number;
// PATCH fills it once). A credit (open_paise < 0) is never due.
type OpeningPayableDto struct {
	ID               string             `json:"id"`
	SupplierID       string             `json:"supplier_id"`
	SupplierName     string             `json:"supplier_name"`
	Kind             string             `json:"kind"`
	Number           string             `json:"number"`
	BillDate         string             `json:"bill_date"`
	DueOn            string             `json:"due_on"`
	TermsDays        int                `json:"terms_days"`
	BillAmountPaise  *int64             `json:"bill_amount_paise"`
	OpenPaise        int64              `json:"open_paise"`
	PaidPaise        int64              `json:"paid_paise"`
	OutstandingPaise int64              `json:"outstanding_paise"`
	AppliedPaise     int64              `json:"applied_paise"`
	ImportID         string             `json:"import_id"`
	Version          int64              `json:"version"`
	CreatedAt        time.Time          `json:"created_at"`
	UpdatedAt        time.Time          `json:"updated_at"`
	MissingFields    []completeness.Gap `json:"missing_fields"`
	// CancelledAt is set once an entry typed wrong was cancelled: it owes nothing and stays as history.
	CancelledAt  *time.Time `json:"cancelled_at"`
	CancelReason string     `json:"cancel_reason"`
}

// FillOpeningPayableRequest is PATCH /purchase/opening-payables/{id}: the number of a bill imported without
// one, filled once.
type FillOpeningPayableRequest struct {
	BillNumber *string `json:"bill_number"`
}

func openingPayableDto(v query.OpeningPayableView) OpeningPayableDto {
	o := v.OpeningPayable
	dto := OpeningPayableDto{
		ID: o.ID().String(), SupplierID: o.SupplierID(), SupplierName: v.SupplierName, Kind: string(o.Kind()), Number: o.Number(),
		BillDate: day(o.BillDate()), DueOn: day(o.DueOn()), TermsDays: o.TermsDays(), BillAmountPaise: o.BillAmountPaise(),
		OpenPaise: o.OpenPaise(), PaidPaise: o.PaidPaise(), OutstandingPaise: o.OutstandingPaise(), AppliedPaise: o.AppliedPaise(), ImportID: o.ImportID(),
		Version: o.Version(), CreatedAt: o.CreatedAt(), UpdatedAt: o.UpdatedAt(), MissingFields: o.MissingFields(),
		CancelReason: o.CancelReason(),
	}
	if at := o.CancelledAt(); !at.IsZero() {
		dto.CancelledAt = &at
	}
	return dto
}

// openingPayableRoutes registers the opening payables (lane OA round 1):
//
//	GET   /api/v1/purchase/opening-payables/{openingPayableId}   read (purchase.payments.read, as the payables)
//	PATCH /api/v1/purchase/opening-payables/{openingPayableId}   fill a bill's missing number once (purchase.suppliers.import)
//	POST  /api/v1/purchase/opening-payables/{openingPayableId}/cancellations   cancel a wrong entry (purchase.suppliers.import)
func (s server) openingPayableRoutes(mux *http.ServeMux, verifier authn.Verifier, validator authn.StampValidator) {
	pu := permission.IdentityPermissions.Purchase
	read := authn.RequirePermission(verifier, validator, pu.Payments.Read)
	fill := authn.RequirePermission(verifier, validator, pu.Suppliers.Import)
	mux.Handle("GET /api/v1/purchase/opening-payables/{openingPayableId}", read(http.HandlerFunc(s.getOpeningPayable)))
	mux.Handle("PATCH /api/v1/purchase/opening-payables/{openingPayableId}", fill(http.HandlerFunc(s.fillOpeningPayable)))
	mux.Handle("POST /api/v1/purchase/opening-payables/{openingPayableId}/cancellations", fill(http.HandlerFunc(s.cancelOpeningPayable)))
}

func (s server) getOpeningPayable(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "openingPayableId")
	if !ok {
		return
	}
	v, err := s.readOpeningPayable(r.Context(), tid, id)
	if err != nil {
		s.fail(w, r, err, "get opening payable")
		return
	}
	writeOK(w, v)
}

func (s server) readOpeningPayable(ctx context.Context, tid tenancy.ID, id string) (OpeningPayableDto, error) {
	v, err := s.a.Queries.GetOpeningPayable.Handle(ctx, query.GetOpeningPayableQuery{TenantID: tid, OpeningPayableID: openingpayable.ID(id)})
	if err != nil {
		return OpeningPayableDto{}, err
	}
	return openingPayableDto(v), nil
}

// fillOpeningPayable fills the number of a bill imported without one, once (fill-only: the same number
// again changes nothing), and answers the opening payable as its GET to a caller who may read it
// (purchase.payments.read), 204 to one who may not (ADR 0074). 404 unknown; 409 bill_number_taken (the
// supplier's bill of that date holds the number); 422 validation_failed (empty, too long, not a bill) and
// field_already_set (a number already set is the old books' history).
func (s server) fillOpeningPayable(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "openingPayableId")
	if !ok {
		return
	}
	var req FillOpeningPayableRequest
	if !decode(w, r, &req) {
		return
	}
	field := openingpayable.FieldBillNumber
	if req.BillNumber == nil || strings.TrimSpace(*req.BillNumber) == "" {
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeValidationFailed, map[string][]string{field: {"required"}})
		return
	}
	err := s.a.Commands.FillOpeningPayableNumber.Handle(r.Context(), command.FillOpeningPayableNumberCommand{
		TenantID: tid, OpeningPayableID: openingpayable.ID(id), Number: *req.BillNumber,
	})
	httpanswer.Answer(w, r, httpanswer.Mutation[OpeningPayableDto]{
		Log: s.log, What: "purchase: read after fill opening payable number", Status: http.StatusOK, Err: err,
		MapErr: func(w http.ResponseWriter, err error) {
			switch {
			case completenesshttp.WriteAlreadySet(w, err, nil):
			case errors.Is(err, openingpayable.ErrDuplicate):
				httpanswer.WriteFieldProblem(w, http.StatusConflict, errCodeBillNumberTaken,
					"the supplier's bill of that date has this number", map[string][]string{field: {errCodeBillNumberTaken}})
			case errors.Is(err, openingpayable.ErrNotABill):
				httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeValidationFailed, map[string][]string{field: {"not_a_bill"}})
			case errors.Is(err, openingpayable.ErrInvalid):
				httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeValidationFailed, map[string][]string{field: {"invalid"}})
			default:
				writeRefusal(w, s.log, r, err, "fill opening payable number")
			}
		},
		MayRead: func(ctx context.Context) bool {
			return authn.Satisfies(ctx, permission.IdentityPermissions.Purchase.Payments.Read)
		},
		Read:      func(ctx context.Context) (OpeningPayableDto, error) { return s.readOpeningPayable(ctx, tid, id) },
		Hidden:    isNotFound,
		WriteJSON: httpanswer.WriteJSON,
	})
}

// cancelOpeningPayable cancels an entry imported wrong, so the right one can be imported; a repeat changes
// nothing. It answers the entry as its GET to a holder of purchase.payments.read, else 204 (ADR 0074). 404
// unknown; 409 opening_payable_settled (money has moved on it); 422 a refused reason.
func (s server) cancelOpeningPayable(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	author, ok := creditAuthor(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "openingPayableId")
	if !ok {
		return
	}
	var req ReasonRequest
	if !decode(w, r, &req) {
		return
	}
	err := s.a.Commands.CancelOpeningPayable.Handle(r.Context(), command.CancelOpeningPayableCommand{
		TenantID: tid, OpeningPayableID: openingpayable.ID(id), Reason: req.Reason, Author: author,
	})
	answerWrite(w, r, s, permission.IdentityPermissions.Purchase.Payments.Read, "cancel opening payable", err, func(ctx context.Context) (OpeningPayableDto, error) {
		return s.readOpeningPayable(ctx, tid, id)
	})
}
