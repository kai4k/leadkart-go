package ports

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/completenesshttp"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/dispatch/app"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/query"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// parseBulkDispatch reads a bulk dispatch body, each note once, or writes the 400 that names what is wrong.
func parseBulkDispatch(w http.ResponseWriter, r *http.Request) ([]command.BulkDispatchNote, bool) {
	var req BulkDispatchRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
		return nil, false
	}
	if len(req.ConsignmentNotes) == 0 {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidSelection, "name at least one consignment note")
		return nil, false
	}
	dockets := make(map[string]string, len(req.ConsignmentNotes))
	notes := make([]command.BulkDispatchNote, 0, len(req.ConsignmentNotes))
	for _, n := range req.ConsignmentNotes {
		id, ok := authn.CanonicalID(n.ConsignmentNoteID)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidConsignmentID, "consignment_note_id must be a UUID")
			return nil, false
		}
		docket := strings.TrimSpace(n.DocketNumber)
		if docket == "" {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeDocketRequired, "each consignment note needs its docket_number")
			return nil, false
		}
		if prior, seen := dockets[id]; seen {
			if prior != docket {
				httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidSelection, "a consignment note is named twice with different docket numbers")
				return nil, false
			}
			continue
		}
		dockets[id] = docket
		notes = append(notes, command.BulkDispatchNote{ConsignmentNoteID: consignmentnote.ID(id), DocketNumber: docket})
	}
	if len(notes) > command.MaxBulkDispatch {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeTooManyConsignmentNotes, "at most 100 consignment notes per call")
		return nil, false
	}
	return notes, true
}

// bulkSkipCode is the code the single dispatch call answers for the same refusal.
func bulkSkipCode(err error) string {
	var missing *completeness.MissingError
	switch {
	case errors.As(err, &missing):
		return completenesshttp.ErrCodeMissingField
	case errors.Is(err, consignmentnote.ErrNotFound):
		return errCodeConsignmentNoteNotFound
	case errors.Is(err, consignmentnote.ErrInvalidTransition):
		return errCodeInvalidStatusTransition
	case errors.Is(err, consignmentnote.ErrDispatchInProgress):
		return errCodeDispatchInProgress
	}
	if te, ok := textlimit.Of(err); ok {
		return te.Code()
	}
	return errCodeInvalidBody
}

// handleBulkDispatch is POST /api/v1/dispatch/consignment-notes/dispatches. A note outside the caller's
// lead scope is skipped as not found, like the single call's 404.
func handleBulkDispatch(log *slog.Logger, a app.Application) http.Handler {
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
		tid := tenant.ID(effTenant)
		notes, ok := parseBulkDispatch(w, r)
		if !ok {
			return
		}
		resp := BulkDispatchResponse{Skipped: []BulkDispatchSkippedDto{}}
		skip := func(id consignmentnote.ID, code string) {
			resp.Skipped = append(resp.Skipped, BulkDispatchSkippedDto{ConsignmentNoteID: id.String(), Code: code})
		}
		visible := make([]command.BulkDispatchNote, 0, len(notes))
		for _, n := range notes {
			_, err := readNoteDto(r.Context(), a, tid, n.ConsignmentNoteID)
			switch {
			case err == nil:
				visible = append(visible, n)
			case errors.Is(err, query.ErrConsignmentNoteNotFound):
				skip(n.ConsignmentNoteID, errCodeConsignmentNoteNotFound)
			default:
				log.ErrorContext(r.Context(), "dispatch: bulk dispatch: scope check", "err", err)
				httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
				return
			}
		}
		out, err := a.Commands.BulkDispatch.Handle(r.Context(), command.BulkDispatchCommand{
			TenantID: tid, Notes: visible, RequestedBy: membership.ID(c.MembershipID),
		})
		if err != nil {
			log.ErrorContext(r.Context(), "dispatch: bulk dispatch", "err", err, "dispatched", out.Dispatched)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		resp.Dispatched = out.Dispatched
		for _, s := range out.Skipped {
			skip(s.ID, bulkSkipCode(s.Reason))
		}
		httpanswer.WriteJSON(w, http.StatusOK, resp)
	})
}
