package ports

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/completenesshttp"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/parcel"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/dispatch/app"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/query"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
)

// AddRoutes registers Dispatch HTTP handlers on mux per Mat Ryer 2024
// canon.
//
// Routes registered here (all under /api/v1/dispatch/):
//
//	POST /api/v1/dispatch/consignment-notes                    create slot (manual)
//	GET  /api/v1/dispatch/consignment-notes?order_id={uuid}    by-order lookup
//	GET  /api/v1/dispatch/consignment-notes/{consignmentNoteId} single read
//	POST /api/v1/dispatch/consignment-notes/dispatches         dispatch up to 100 notes
//	POST /api/v1/dispatch/consignment-notes/{id}/dispatch      pending | dispatch_failed → dispatching
//	POST /api/v1/dispatch/consignment-notes/{id}/in-transit    dispatched → in_transit
//	POST /api/v1/dispatch/consignment-notes/{id}/delivered     → delivered (terminal)
//	POST /api/v1/dispatch/consignment-notes/{id}/failed        → failed (terminal)
//	POST /api/v1/dispatch/consignment-notes/{id}/redispatch    failed → dispatched, same invoice
//	POST /api/v1/dispatch/consignment-notes/{id}/shipment-amendments correct the carrier and docket of sent goods
//	POST /api/v1/dispatch/consignment-notes/{id}/status-corrections  take back the last recorded status
//	PUT  /api/v1/dispatch/consignment-notes/{id}/eway-bills     record or replace the e-way bill
//
// Per-handler permission gates (ADR 0036 closed-set catalog):
//
//	read:   dispatch.consignment_notes.read
//	manage: dispatch.consignment_notes.manage (create + all transitions)
func AddRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator, exporter *tablehttp.Exporter, requests tablehttp.Requester) {
	if verifier == nil || stampValidator == nil {
		return
	}
	addReportRoutes(mux, log, a, verifier, stampValidator, exporter, requests)

	read := authn.RequirePermission(verifier, stampValidator, permission.IdentityPermissions.Dispatch.ConsignmentNotes.Read)
	manage := authn.RequirePermission(verifier, stampValidator, permission.IdentityPermissions.Dispatch.ConsignmentNotes.Manage)

	mux.Handle("POST /api/v1/dispatch/consignment-notes", manage(handleCreate(log, a)))
	mux.Handle("GET /api/v1/dispatch/consignment-notes", read(handleGetByOrder(log, a)))
	mux.Handle("GET /api/v1/dispatch/consignment-notes/{consignmentNoteId}", read(handleGet(log, a)))
	mux.Handle("POST /api/v1/dispatch/consignment-notes/dispatches", manage(handleBulkDispatch(log, a)))
	mux.Handle("POST /api/v1/dispatch/consignment-notes/{consignmentNoteId}/dispatch", manage(handleRequestDispatch(log, a)))
	mux.Handle("POST /api/v1/dispatch/consignment-notes/{consignmentNoteId}/in-transit", manage(handleMarkInTransit(log, a)))
	mux.Handle("POST /api/v1/dispatch/consignment-notes/{consignmentNoteId}/delivered", manage(handleMarkDelivered(log, a)))
	mux.Handle("POST /api/v1/dispatch/consignment-notes/{consignmentNoteId}/failed", manage(handleMarkFailed(log, a)))
	mux.Handle("POST /api/v1/dispatch/consignment-notes/{consignmentNoteId}/redispatch", manage(handleRedispatch(log, a)))
	mux.Handle("POST /api/v1/dispatch/consignment-notes/{consignmentNoteId}/shipment-amendments", manage(handleAmendShipment(log, a)))
	mux.Handle("POST /api/v1/dispatch/consignment-notes/{consignmentNoteId}/status-corrections", manage(handleCorrectStatus(log, a)))
	mux.Handle("PUT /api/v1/dispatch/consignment-notes/{consignmentNoteId}/eway-bills", manage(handleRecordEwayBill(log, a)))
}

// ----- Handlers -------------------------------------------------------------

func handleCreate(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenancy.ID(effTenant)
		var req CreateConsignmentNoteRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		orderID, ok := authn.CanonicalID(req.OrderID)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidOrderID, "order_id must be a UUID")
			return
		}
		// the order must exist for every caller, the all scope included (404 order_not_found)
		leadID, exists, err := a.OrderLeads.LeadOfOrder(r.Context(), tenancy.ID(tid), orderID)
		if err != nil {
			log.ErrorContext(r.Context(), "dispatch: create consignment note: order lookup", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		if !exists {
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeOrderNotFound, "")
			return
		}
		visible, err := orderInScope(r.Context(), a, tid, orderID)
		if err != nil {
			log.ErrorContext(r.Context(), "dispatch: create consignment note: scope", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		if !visible {
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeOrderNotFound, "")
			return
		}
		// by hand, a note is opened only for packed goods that have not left
		shipment, err := a.Shipments.OrderShipment(r.Context(), tid, orderID)
		if err != nil {
			log.ErrorContext(r.Context(), "dispatch: create consignment note: order state", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		if !shipment.AwaitsNote {
			httpanswer.WriteProblem(w, http.StatusConflict, errCodeOrderNotPacked, "a consignment note is for a packed order that has not left")
			return
		}
		out, err := a.Commands.CreateConsignmentNote.Handle(r.Context(), command.CreateConsignmentNoteCommand{
			TenantID:              tid,
			OrderID:               consignmentnote.OrderID(orderID),
			CustomerLeadID:        consignmentnote.LeadID(leadID),
			CarrierName:           req.CarrierName,
			BoxCount:              req.BoxCount,
			WeightGrams:           req.WeightGrams,
			ExpectedDeliveryAt:    req.ExpectedDeliveryAt,
			CreatedByMembershipID: memberid.ID(c.MembershipID),
		})
		switch {
		case err == nil:
			status := http.StatusCreated
			if out.AlreadyExisted {
				status = http.StatusOK
			}
			httpanswer.WriteJSON(w, status, CreateConsignmentNoteResponse{
				ConsignmentNoteID: out.ConsignmentNoteID.String(),
				AlreadyExisted:    out.AlreadyExisted,
			})
		case errors.Is(err, consignmentnote.ErrInvalid):
			writeInvalid(w, err)
		default:
			log.ErrorContext(r.Context(), "dispatch: create consignment note", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
		}
	})
}

func handleGet(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenancy.ID(effTenant)
		id, ok := parseConsignmentNoteID(w, r)
		if !ok {
			return
		}
		dto, err := readNoteDto(r.Context(), a, tid, id)
		switch {
		case errors.Is(err, query.ErrConsignmentNoteNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeConsignmentNoteNotFound, "")
		case err != nil:
			log.ErrorContext(r.Context(), "dispatch: get consignment note", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
		default:
			httpanswer.WriteJSON(w, http.StatusOK, dto)
		}
	})
}

// readNoteDto is the single-note read shared by GET /dispatch/consignment-notes/{id}
// and every note write's answer (ADR 0074).
func readNoteDto(ctx context.Context, a app.Application, tid tenancy.ID, id consignmentnote.ID) (ConsignmentNoteDto, error) {
	got, err := a.Queries.GetConsignmentNote.Handle(ctx, query.GetConsignmentNoteQuery{TenantID: tid, ConsignmentNoteID: id})
	if err != nil {
		return ConsignmentNoteDto{}, err
	}
	// a note follows its order's lead scope: outside it, the note does not exist (ADR 0076 N-9)
	visible, err := orderInScope(ctx, a, tid, got.OrderID)
	if err != nil {
		return ConsignmentNoteDto{}, err
	}
	if !visible {
		return ConsignmentNoteDto{}, query.ErrConsignmentNoteNotFound
	}
	return noteWithEwayRule(ctx, a, tid, *got)
}

// noteWithEwayRule is a single note's wire shape with how its company treats a missing e-way bill.
func noteWithEwayRule(ctx context.Context, a app.Application, tid tenancy.ID, v query.ConsignmentNoteView) (ConsignmentNoteDto, error) {
	blocks, err := a.EwayRule.EwayBlocks(ctx, tid)
	if err != nil {
		return ConsignmentNoteDto{}, err
	}
	dto := consignmentNoteToDto(v)
	dto.EwayEnforcement = commercepolicy.EwayWarn
	if blocks {
		dto.EwayEnforcement = commercepolicy.EwayBlock
	}
	return dto, nil
}

func handleGetByOrder(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenancy.ID(effTenant)
		rawOrderID := r.URL.Query().Get("order_id")
		if rawOrderID == "" {
			listNotes(w, r, log, a, tid) // C-3: without order_id the same path is the list
			return
		}
		// order_id answers ONE note; a list parameter beside it is a client mistake, shown, never dropped
		for _, p := range notesListKeys {
			if r.URL.Query().Has(p) {
				httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidFilter, "order_id cannot be combined with "+p+": it answers one note, not a list")
				return
			}
		}
		orderID, ok := authn.CanonicalID(rawOrderID)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidOrderID, "order_id must be a UUID")
			return
		}
		visible, err := orderInScope(r.Context(), a, tid, orderID)
		if err != nil {
			log.ErrorContext(r.Context(), "dispatch: get consignment note by order: scope", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		if !visible {
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeConsignmentNoteNotFound, "")
			return
		}
		got, err := a.Queries.GetConsignmentNoteByOrder.Handle(r.Context(), query.GetConsignmentNoteByOrderQuery{
			TenantID: tid, OrderID: consignmentnote.OrderID(orderID),
		})
		var dto ConsignmentNoteDto
		if err == nil {
			dto, err = noteWithEwayRule(r.Context(), a, tid, *got)
		}
		switch {
		case errors.Is(err, query.ErrConsignmentNoteNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeConsignmentNoteNotFound, "")
		case err != nil:
			log.ErrorContext(r.Context(), "dispatch: get consignment note by order", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
		default:
			httpanswer.WriteJSON(w, http.StatusOK, dto)
		}
	})
}

func handleRequestDispatch(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, id, ok := actorTenantID(w, r)
		if !ok {
			return
		}
		var req MarkDispatchedRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		if strings.TrimSpace(req.DocketNumber) == "" {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeDocketRequired, "docket_number is required")
			return
		}
		if !requireNoteInScope(w, log, r, a, tid, id, "mark dispatched") {
			return
		}
		err := a.Commands.RequestDispatch.Handle(r.Context(), command.RequestDispatchCommand{
			TenantID: tid, ConsignmentNoteID: id,
			DocketNumber: req.DocketNumber,
			RequestedBy:  actor,
		})
		writeNoteResult(w, log, r, a, tid, id, "request dispatch", err)
	})
}

func handleMarkInTransit(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, id, ok := actorTenantID(w, r)
		if !ok {
			return
		}
		if !requireNoteInScope(w, log, r, a, tid, id, "mark in transit") {
			return
		}
		err := a.Commands.MarkInTransit.Handle(r.Context(), command.MarkInTransitCommand{
			TenantID: tid, ConsignmentNoteID: id,
			TransitionedByMembership: actor,
		})
		writeNoteResult(w, log, r, a, tid, id, "mark in transit", err)
	})
}

func handleMarkDelivered(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, id, ok := actorTenantID(w, r)
		if !ok {
			return
		}
		if !requireNoteInScope(w, log, r, a, tid, id, "mark delivered") {
			return
		}
		err := a.Commands.MarkDelivered.Handle(r.Context(), command.MarkDeliveredCommand{
			TenantID: tid, ConsignmentNoteID: id,
			TransitionedByMembership: actor,
		})
		writeNoteResult(w, log, r, a, tid, id, "mark delivered", err)
	})
}

func handleMarkFailed(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, id, ok := actorTenantID(w, r)
		if !ok {
			return
		}
		var req MarkFailedRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		if strings.TrimSpace(req.Reason) == "" {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeReasonRequired, "reason is required")
			return
		}
		if !requireNoteInScope(w, log, r, a, tid, id, "mark failed") {
			return
		}
		err := a.Commands.MarkFailed.Handle(r.Context(), command.MarkFailedCommand{
			TenantID: tid, ConsignmentNoteID: id,
			Reason:                   req.Reason,
			TransitionedByMembership: actor,
		})
		writeNoteResult(w, log, r, a, tid, id, "mark failed", err)
	})
}

func handleRedispatch(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, id, ok := actorTenantID(w, r)
		if !ok {
			return
		}
		var req MarkDispatchedRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		if strings.TrimSpace(req.DocketNumber) == "" {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeDocketRequired, "docket_number is required")
			return
		}
		if !requireNoteInScope(w, log, r, a, tid, id, "redispatch") {
			return
		}
		err := a.Commands.Redispatch.Handle(r.Context(), command.RedispatchCommand{
			TenantID: tid, ConsignmentNoteID: id, DocketNumber: req.DocketNumber, RequestedBy: actor,
		})
		writeNoteResult(w, log, r, a, tid, id, "redispatch", err)
	})
}

func handleRecordEwayBill(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, id, ok := actorTenantID(w, r)
		if !ok {
			return
		}
		var req RecordEwayBillRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		date, dateErr := time.Parse(time.DateOnly, req.Date)
		until, untilErr := time.Parse(time.DateOnly, req.ValidUntil)
		if dateErr != nil || untilErr != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidEwayDate, "date and valid_until are days, YYYY-MM-DD")
			return
		}
		if !requireNoteInScope(w, log, r, a, tid, id, "record e-way bill") {
			return
		}
		err := a.Commands.RecordEwayBill.Handle(r.Context(), command.RecordEwayBillCommand{
			TenantID: tid, ConsignmentNoteID: id, By: actor,
			Bill: consignmentnote.EwayBill{
				Number: req.Number, Date: date, ValidUntil: until, VehicleNumber: req.VehicleNumber,
				TransporterID: req.TransporterID, TransporterName: req.TransporterName,
			},
		})
		writeNoteResult(w, log, r, a, tid, id, "record e-way bill", err)
	})
}

// ----- Helpers --------------------------------------------------------------

// actorTenantID resolves the actor membership + tenant + path id common
// to every transition handler, writing the appropriate error response +
// returning ok=false when any precondition fails. It deliberately returns
// the memberid.ID (not the JWT claims struct) so this port does not
// import identity's private app/jwt layer (TestArch_NoCrossModuleImports).
func actorTenantID(w http.ResponseWriter, r *http.Request) (memberid.ID, tenancy.ID, consignmentnote.ID, bool) {
	c, ok := authn.ClaimsFromContext(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
		return "", "", "", false
	}
	effTenant, ok := authn.EffectiveTenantID(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
		return "", "", "", false
	}
	tid := tenancy.ID(effTenant)
	id, ok := parseConsignmentNoteID(w, r)
	if !ok {
		return "", "", "", false
	}
	return memberid.ID(c.MembershipID), tid, id, true
}

func parseConsignmentNoteID(w http.ResponseWriter, r *http.Request) (consignmentnote.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("consignmentNoteId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidConsignmentID, "consignmentNoteId must be a UUID")
		return "", false
	}
	return consignmentnote.ID(id), true
}

// writeInvalid answers 422 for a domain refusal: the stable code of the rule
// broken when it has one (a pack rule from common/parcel, a text over its
// limit), else the generic invalid_body.
func writeInvalid(w http.ResponseWriter, err error) {
	var pe *parcel.Error
	if errors.As(err, &pe) {
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, pe.Code, pe.Detail)
		return
	}
	if te, ok := textlimit.Of(err); ok {
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, te.Code(), te.Error())
		return
	}
	httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeInvalidBody, err.Error())
}

// writeNoteResult answers a consignment-note write (ADR 0074): the note as GET
// /dispatch/consignment-notes/{id} returns it, to a caller who holds
// dispatch.consignment_notes.read; otherwise 204 once the write committed.
func writeNoteResult(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenancy.ID, id consignmentnote.ID, op string, err error) {
	httpanswer.Answer(w, r, httpanswer.Mutation[ConsignmentNoteDto]{
		Log: log, What: "dispatch: read consignment note after " + op, Status: http.StatusOK, Err: err,
		MapErr: func(w http.ResponseWriter, err error) { mapMutationErr(w, log, r, err, op) },
		MayRead: func(ctx context.Context) bool {
			return authn.Satisfies(ctx, permission.IdentityPermissions.Dispatch.ConsignmentNotes.Read)
		},
		Read: func(ctx context.Context) (ConsignmentNoteDto, error) {
			return readNoteDto(ctx, a, tid, id)
		},
		Hidden:    func(err error) bool { return errors.Is(err, query.ErrConsignmentNoteNotFound) },
		WriteJSON: httpanswer.WriteJSON,
	})
}

// mapMutationErr maps a failed consignment-note write (err is never nil); success is [writeNoteResult].
func mapMutationErr(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error, op string) {
	switch {
	case completenesshttp.WriteProblem(w, err):
		// the customer has no address or pincode (422 missing_field naming the lead)
	case errors.Is(err, consignmentnote.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeConsignmentNoteNotFound, "")
	case errors.Is(err, consignmentnote.ErrInvalidTransition):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeInvalidStatusTransition, err.Error())
	case errors.Is(err, consignmentnote.ErrDispatchInProgress):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeDispatchInProgress, "the note is being dispatched: the order and the stock are still moving; wait for the result")
	case errors.Is(err, consignmentnote.ErrEwayBillRequired):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeEwayBillRequired, "goods over ₹50,000 need an e-way bill before dispatch: record it on the note")
	case errors.Is(err, consignmentnote.ErrInvoicePending):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeInvoicePending, "the order's invoice is not issued yet: dispatch once it is")
	case errors.Is(err, consignmentnote.ErrNoteClosed):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeNoteClosed, "the note is delivered, failed or withdrawn")
	case errors.Is(err, consignmentnote.ErrInvalid):
		writeInvalid(w, err)
	default:
		log.ErrorContext(r.Context(), "dispatch: "+op, "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
	}
}

func consignmentNoteToDto(v query.ConsignmentNoteView) ConsignmentNoteDto {
	return ConsignmentNoteDto{
		ID:                    v.ID,
		TenantID:              v.TenantID,
		OrderID:               v.OrderID,
		OrderNumberDisplay:    v.OrderNumberDisplay,
		CustomerName:          v.CustomerName,
		Status:                v.Status,
		CarrierName:           v.CarrierName,
		DocketNumber:          v.DocketNumber,
		BoxCount:              v.BoxCount,
		WeightGrams:           v.WeightGrams,
		ExpectedDeliveryAt:    v.ExpectedDeliveryAt,
		DispatchedAt:          v.DispatchedAt,
		InTransitAt:           v.InTransitAt,
		DeliveredAt:           v.DeliveredAt,
		FailedAt:              v.FailedAt,
		FailureReason:         v.FailureReason,
		CorrectionReason:      v.CorrectionReason,
		DispatchRequestedAt:   v.DispatchRequestedAt,
		Stalled:               v.Stalled,
		DispatchFailure:       dispatchFailureOf(v),
		PackedAt:              v.PackedAt,
		WithdrawnAt:           v.WithdrawnAt,
		PendingRepack:         pendingRepackDtoOf(v.PendingRepack),
		CreatedAt:             v.CreatedAt,
		CreatedByMembershipID: v.CreatedByMembershipID,
		Version:               v.Version,
		InvoiceNumber:         v.InvoiceNumber,
		EwayValuePaise:        v.EwayValuePaise,
		EwayBill:              ewayBillDtoOf(v.EwayBill),
		EwayNeeded:            v.EwayNeeded,
	}
}

// ewayBillDtoOf is the wire shape of the recorded bill; nil when none.
func ewayBillDtoOf(b *consignmentnote.EwayBill) *EwayBillDto {
	if b == nil {
		return nil
	}
	return &EwayBillDto{Number: b.Number, Date: b.Date.Format(time.DateOnly), ValidUntil: b.ValidUntil.Format(time.DateOnly),
		VehicleNumber: b.VehicleNumber, TransporterID: b.TransporterID, TransporterName: b.TransporterName, RecordedAt: b.RecordedAt}
}

// pendingRepackDtoOf is the wire shape of a pack recorded on the note; nil when none.
func pendingRepackDtoOf(p *query.PendingRepackView) *PendingRepackDto {
	if p == nil {
		return nil
	}
	return &PendingRepackDto{PackedAt: p.PackedAt, CarrierName: p.CarrierName, BoxCount: p.BoxCount, WeightGrams: p.WeightGrams,
		ExpectedDeliveryAt: p.ExpectedDeliveryAt}
}

// dispatchFailureOf is the failure of the last attempt a note carries: only a dispatch_failed note shows one (a later failure by a person or a cancelled order has its own reason).
func dispatchFailureOf(v query.ConsignmentNoteView) *DispatchFailureDto {
	if v.Status != consignmentnote.StatusDispatchFailed.String() || v.DispatchFailureCode == "" || v.DispatchFailedAt == nil {
		return nil
	}
	return &DispatchFailureDto{Code: v.DispatchFailureCode, FailedAt: *v.DispatchFailedAt}
}
