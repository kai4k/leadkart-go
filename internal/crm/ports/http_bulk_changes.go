package ports

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// errCodeCommandIDRequired is a bulk reminder call sent without X-Command-Id: each reminder's id is derived from it.
const errCodeCommandIDRequired = bulkimport.ErrCodeCommandIDRequired

// BulkChangeStageRequest is the body for POST /api/v1/crm/leads/stage-changes: up to 200 leads to one stage; a lost
// stage needs lost_reason.
type BulkChangeStageRequest struct {
	LeadIDs    []string `json:"lead_ids"`
	Stage      string   `json:"stage"`
	LostReason string   `json:"lost_reason,omitzero"`
}

// BulkChangeTemperatureRequest is the body for POST /api/v1/crm/leads/temperature-changes.
type BulkChangeTemperatureRequest struct {
	LeadIDs     []string `json:"lead_ids"`
	Temperature string   `json:"temperature"`
}

// BulkAddRemindersRequest is the body for POST /api/v1/crm/leads/reminder-additions: one manual reminder per lead.
type BulkAddRemindersRequest struct {
	LeadIDs []string  `json:"lead_ids"`
	DueAt   time.Time `json:"due_at"`
	Notes   string    `json:"notes,omitzero"`
}

// BulkChangeResponse is the answer of a bulk change: the batch id of the call, how many leads changed and the
// leads it skipped with why (lead_not_found, lead_terminal, stage_not_allowed, unchanged).
type BulkChangeResponse struct {
	BatchID string              `json:"batch_id"`
	Changed int                 `json:"changed"`
	Skipped []BulkAssignSkipped `json:"skipped"`
}

// bulkChange is the one shape of the three handlers: decode the body, parse the lead ids, build the command and
// answer the result. build turns the decoded body into the call (or the 400 / 422 that names what is wrong).
func bulkChange[Req any](log *slog.Logger, a app.Application, what string,
	build func(req Req, sel command.BulkLeadsSelection) (func(*http.Request) (command.BulkChangeResult, error), *bulkRefusal),
	ids func(Req) []string,
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		var req Req
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		sel := command.BulkLeadsSelection{TenantID: tenant.ID(effTenant), ChangedBy: c.MembershipID}
		raw := ids(req)
		if len(raw) == 0 {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidSelection, "name at least one lead")
			return
		}
		// The limit counts distinct leads: a lead named twice is one.
		seen := make(map[string]struct{}, len(raw))
		for _, s := range raw {
			id, ok := authn.CanonicalID(s)
			if !ok {
				httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidLeadID, "lead ids must be UUIDs")
				return
			}
			if _, dup := seen[id]; !dup {
				seen[id] = struct{}{}
				sel.LeadIDs = append(sel.LeadIDs, crmlead.ID(id))
			}
		}
		if len(sel.LeadIDs) > command.MaxBulkChangeLeads {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeTooManyLeads, "at most 200 leads per call")
			return
		}
		scope, ok := scopeOr500(w, r, log, a)
		if !ok {
			return
		}
		sel.OnlyAssignedTo = scope
		run, bad := build(req, sel)
		if bad != nil {
			httpanswer.WriteProblem(w, bad.status, bad.code, bad.message)
			return
		}
		out, err := run(r)
		switch {
		case errors.Is(err, command.ErrBulkTooMany):
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeTooManyLeads, "at most 200 leads per call")
			return
		case errors.Is(err, command.ErrBulkCommandIDRequired):
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeCommandIDRequired, "send X-Command-Id (a UUID); send the same one when retrying")
			return
		case errors.Is(err, textlimit.ErrInvalid):
			writeTooLong(w, err)
			return
		case err != nil:
			log.ErrorContext(r.Context(), "crm: "+what, "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		resp := BulkChangeResponse{BatchID: out.BatchID, Changed: out.Changed, Skipped: make([]BulkAssignSkipped, 0, len(out.Skipped))}
		for _, s := range out.Skipped {
			resp.Skipped = append(resp.Skipped, BulkAssignSkipped{LeadID: s.ID.String(), Code: s.Code})
		}
		httpanswer.WriteJSON(w, http.StatusOK, resp)
	})
}

// bulkRefusal is a request the body itself refuses, before any lead is touched.
type bulkRefusal struct {
	status  int
	code    string
	message string
}

// handleBulkChangeStage is POST /api/v1/crm/leads/stage-changes: each lead moves as a one-lead stage change would
// (converted and lost included); a lead that cannot is skipped and named.
func handleBulkChangeStage(log *slog.Logger, a app.Application) http.Handler {
	return bulkChange(log, a, "bulk change stage",
		func(req BulkChangeStageRequest, sel command.BulkLeadsSelection) (func(*http.Request) (command.BulkChangeResult, error), *bulkRefusal) {
			stage, err := crmlead.ParseStage(req.Stage)
			if err != nil {
				return nil, &bulkRefusal{http.StatusBadRequest, errCodeInvalidStage, err.Error()}
			}
			reason := strings.TrimSpace(req.LostReason)
			if stage == crmlead.StageLost && reason == "" {
				return nil, &bulkRefusal{http.StatusUnprocessableEntity, errCodeReasonRequired, "lost_reason is required for stage lost"}
			}
			return func(r *http.Request) (command.BulkChangeResult, error) {
				return a.Commands.BulkChangeStage.Handle(r.Context(), command.BulkChangeStageCommand{BulkLeadsSelection: sel, Stage: stage, LostReason: reason})
			}, nil
		}, func(req BulkChangeStageRequest) []string { return req.LeadIDs })
}

// handleBulkChangeTemperature is POST /api/v1/crm/leads/temperature-changes.
func handleBulkChangeTemperature(log *slog.Logger, a app.Application) http.Handler {
	return bulkChange(log, a, "bulk change temperature",
		func(req BulkChangeTemperatureRequest, sel command.BulkLeadsSelection) (func(*http.Request) (command.BulkChangeResult, error), *bulkRefusal) {
			temp, err := crmlead.ParseTemperature(req.Temperature)
			if err != nil {
				return nil, &bulkRefusal{http.StatusBadRequest, errCodeInvalidTemperature, err.Error()}
			}
			return func(r *http.Request) (command.BulkChangeResult, error) {
				return a.Commands.BulkChangeTemperature.Handle(r.Context(), command.BulkChangeTemperatureCommand{BulkLeadsSelection: sel, Temperature: temp})
			}, nil
		}, func(req BulkChangeTemperatureRequest) []string { return req.LeadIDs })
}

// handleBulkAddReminders is POST /api/v1/crm/leads/reminder-additions: one manual reminder per lead, for its owner
// (the caller when it has none); a lost lead takes none.
func handleBulkAddReminders(log *slog.Logger, a app.Application) http.Handler {
	return bulkChange(log, a, "bulk add reminders",
		func(req BulkAddRemindersRequest, sel command.BulkLeadsSelection) (func(*http.Request) (command.BulkChangeResult, error), *bulkRefusal) {
			if req.DueAt.IsZero() {
				return nil, &bulkRefusal{http.StatusUnprocessableEntity, errCodeInvalidDueAt, "due_at is required (RFC 3339)"}
			}
			return func(r *http.Request) (command.BulkChangeResult, error) {
				return a.Commands.BulkAddReminders.Handle(r.Context(), command.BulkAddReminderCommand{BulkLeadsSelection: sel, DueAt: req.DueAt, Notes: req.Notes,
					CommandID: canonicalCommandID(r)})
			}, nil
		}, func(req BulkAddRemindersRequest) []string { return req.LeadIDs })
}

// canonicalCommandID is the request's X-Command-Id as a lowercase UUID, "" when it names none or is not one (the
// call then answers command_id_required): a reminder id is derived from it, so one call retried with its id in
// another case must derive the same ids.
func canonicalCommandID(r *http.Request) string {
	id, err := uuid.Parse(strings.TrimSpace(r.Header.Get(idempotency.CommandIDHeader)))
	if err != nil {
		return ""
	}
	return id.String()
}
