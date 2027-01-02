package ports

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadsettings"
)

// tenantOr401 is the company the caller acts for.
func tenantOr401(w http.ResponseWriter, r *http.Request) (tenancy.ID, bool) {
	tid, ok := authn.EffectiveTenantID(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
		return "", false
	}
	return tenancy.ID(tid), true
}

// decodeStrict reads a JSON body, refusing a field the route does not take.
func decodeStrict(w http.ResponseWriter, r *http.Request, into any) bool {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not the JSON this route takes")
		return false
	}
	return true
}

func internalError(w http.ResponseWriter, r *http.Request, log *slog.Logger, op string, err error) {
	log.ErrorContext(r.Context(), "crm: "+op, "err", err)
	httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
}

// handleGetLeadSettings is GET /api/v1/crm/lead-settings.
func handleGetLeadSettings(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenantOr401(w, r)
		if !ok {
			return
		}
		writeLeadSettings(w, r, log, a, tid)
	})
}

// handleSetLeadSettings is PUT /api/v1/crm/lead-settings: it replaces the settings and answers them as stored.
func handleSetLeadSettings(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenantOr401(w, r)
		if !ok {
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		var req SetLeadSettingsRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		fields := make([]leadsettings.CustomField, len(req.CustomFields))
		for i, f := range req.CustomFields {
			fields[i] = leadsettings.CustomField(f)
		}
		err := a.Commands.SaveLeadSettings.Handle(r.Context(), command.SaveLeadSettingsCommand{TenantID: tid, By: c.MembershipID, Input: leadsettings.Input{
			MatureAfterDays: req.MatureAfterDays, WebFormEnabled: req.WebFormEnabled, WebFormTitle: req.WebFormTitle, CustomFields: fields,
		}})
		switch {
		case httpanswer.WriteInputRefusal(w, err):
		case err != nil:
			internalError(w, r, log, "save lead settings", err)
		default:
			writeLeadSettings(w, r, log, a, tid)
		}
	})
}

func writeLeadSettings(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, tid tenancy.ID) {
	v, err := a.Queries.GetLeadSettings.Handle(r.Context(), tid)
	if err != nil {
		internalError(w, r, log, "get lead settings", err)
		return
	}
	out := LeadSettingsDto{
		MatureAfterDays: v.MatureAfterDays,
		WebForm:         WebFormSettingsDto{Enabled: v.WebFormKey != "", Key: v.WebFormKey, Title: v.WebFormTitle},
		CustomFields:    make([]CustomFieldDto, len(v.CustomFields)),
		Version:         v.Version, UpdatedAt: v.UpdatedAt, UpdatedByMembershipID: v.UpdatedBy,
	}
	for i, f := range v.CustomFields {
		out.CustomFields[i] = CustomFieldDto(f)
	}
	httpanswer.WriteJSON(w, http.StatusOK, out)
}
