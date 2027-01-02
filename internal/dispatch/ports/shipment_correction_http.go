package ports

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/dispatch/app"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
)

func handleAmendShipment(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, id, ok := actorTenantID(w, r)
		if !ok {
			return
		}
		var req AmendShipmentRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		if !requireNoteInScope(w, log, r, a, tid, id, "amend shipment") {
			return
		}
		err := a.Commands.AmendShipment.Handle(r.Context(), command.AmendShipmentCommand{
			TenantID: tid, ConsignmentNoteID: id,
			CarrierName: req.CarrierName, DocketNumber: req.DocketNumber, Reason: req.Reason,
		})
		writeNoteResult(w, log, r, a, tid, id, "amend shipment", err)
	})
}

func handleCorrectStatus(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tid, id, ok := actorTenantID(w, r)
		if !ok {
			return
		}
		var req CorrectStatusRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		if !requireNoteInScope(w, log, r, a, tid, id, "correct status") {
			return
		}
		err := a.Commands.CorrectStatus.Handle(r.Context(), command.CorrectStatusCommand{
			TenantID: tid, ConsignmentNoteID: id,
			From: consignmentnote.Status(req.FromStatus), Reason: req.Reason, CorrectedBy: actor,
		})
		writeNoteResult(w, log, r, a, tid, id, "correct status", err)
	})
}
