package ports

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/drugschedule"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/lifecycle"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/companysettings/app"
	"github.com/leadkart/leadkart-go/internal/companysettings/app/command"
	"github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/commercesettings"
)

// AddRoutes registers the company commerce settings HTTP handlers on mux. When
// verifier or stampValidator is nil the block stays unregistered (fixtures that
// only exercise unauthenticated surface pass nil).
//
// Gates: reading the policy, its history and the GST list rides
// company_settings.read (the rate list also opens to catalogue readers, who pick
// a rate when they create a product); PATCH /commerce-settings is open to either
// write permission and the aggregate enforces which one each changed key needs;
// the GST list changes under company_settings.tax.manage. Both write permissions
// are held only at the Administrator tier or above (owner ruling 2026-11-23).
func AddRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator) {
	if verifier == nil || stampValidator == nil {
		return
	}
	p := permission.IdentityPermissions
	settingsRead := authn.RequirePermission(verifier, stampValidator, p.CompanySettings.Read)
	settingsWrite := authn.RequireAnyPermission(verifier, stampValidator, p.CompanySettings.Manage, p.CompanySettings.TaxManage)
	ratesRead := authn.RequireAnyPermission(verifier, stampValidator,
		p.CompanySettings.Read, p.Inventory.Catalog.Read, p.Inventory.Catalog.Manage)
	taxManage := authn.RequirePermission(verifier, stampValidator, p.CompanySettings.TaxManage)
	// The class list is the picker of the product form, so catalogue readers read it too.
	classesRead := ratesRead

	mux.Handle("GET /api/v1/company/commerce-settings", settingsRead(handleGetSettings(log, a)))
	mux.Handle("PATCH /api/v1/company/commerce-settings", settingsWrite(handlePatchSettings(log, a)))
	mux.Handle("GET /api/v1/company/commerce-settings/history", settingsRead(handleListHistory(log, a)))
	mux.Handle("GET /api/v1/company/gst-rates", ratesRead(handleListGSTRates(log, a)))
	mux.Handle("POST /api/v1/company/gst-rates", taxManage(handleCreateGSTRate(log, a)))
	mux.Handle("PATCH /api/v1/company/gst-rates/{rateId}", taxManage(handlePatchGSTRate(log, a)))
	mux.Handle("GET /api/v1/company/drug-schedule-classes", classesRead(handleListScheduleClasses(log, a)))
	mux.Handle("POST /api/v1/company/drug-schedule-classes", taxManage(handleCreateScheduleClass(log, a)))
	mux.Handle("PATCH /api/v1/company/drug-schedule-classes/{classId}", taxManage(handlePatchScheduleClass(log, a)))
	// the company's bank accounts: read by company settings and by accounts (who build deposit slips),
	// changed under company_settings.manage
	manage := authn.RequirePermission(verifier, stampValidator, p.CompanySettings.Manage)
	accountsRead := authn.RequireAnyPermission(verifier, stampValidator, p.CompanySettings.Read, p.Orders.Cheques.Reconcile)
	mux.Handle("GET /api/v1/company/bank-accounts", accountsRead(handleListBankAccounts(log, a)))
	mux.Handle("POST /api/v1/company/bank-accounts", manage(handleCreateBankAccount(log, a)))
	mux.Handle("PUT /api/v1/company/bank-accounts/{accountId}", manage(handleUpdateBankAccount(log, a)))
	mux.Handle("POST /api/v1/company/bank-accounts/{accountId}/deactivations", manage(handleSetBankAccountActive(log, a, false)))
	mux.Handle("POST /api/v1/company/bank-accounts/{accountId}/activations", manage(handleSetBankAccountActive(log, a, true)))
	// what the company prints on its documents.
	mux.Handle("GET /api/v1/company/document-settings", settingsRead(handleGetDocumentSettings(log, a)))
	mux.Handle("PUT /api/v1/company/document-settings", manage(handlePutDocumentSettings(log, a)))
	mux.Handle("POST /api/v1/company/drug-schedule-classes/{classId}/deactivate", taxManage(handleChangeScheduleClassStatus(log, a, false)))
	mux.Handle("POST /api/v1/company/drug-schedule-classes/{classId}/reactivate", taxManage(handleChangeScheduleClassStatus(log, a, true)))
}

// ----- Handlers --------------------------------------------------------------

func handleGetSettings(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		v, err := a.Queries.GetSettings.Handle(r.Context(), query.GetSettingsQuery{TenantID: tenancy.ID(effTenant)})
		if err != nil {
			log.ErrorContext(r.Context(), "get company settings failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, settingsViewToDto(v))
	})
}

func handlePatchSettings(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		op := ""
		if c.Act != nil {
			op = c.Act.Sub
		}
		var req PatchSettingsRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		errs := commercepolicy.FieldErrors{}
		if req.ExpectedVersion == nil {
			errs["expected_version"] = []string{commercepolicy.CodeRequired}
		} else if *req.ExpectedVersion < 0 {
			errs["expected_version"] = []string{commercepolicy.CodeOutOfRange}
		}
		changes := flattenChanges(req.Changes)
		if len(changes) == 0 {
			errs["changes"] = []string{commercepolicy.CodeRequired}
		}
		if len(errs) > 0 {
			httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed, errs)
			return
		}
		res, err := a.Commands.ChangeSettings.Handle(r.Context(), command.ChangeSettingsCommand{
			TenantID: tenancy.ID(effTenant), ExpectedVersion: *req.ExpectedVersion, Changes: changes, Reason: req.Reason,
			ActorMembershipID: memberid.ID(authn.ActorMembershipID(r.Context())), ImpersonatorOperatorID: op,
			MayManage:    authn.Satisfies(r.Context(), permission.IdentityPermissions.CompanySettings.Manage),
			MayManageTax: authn.Satisfies(r.Context(), permission.IdentityPermissions.CompanySettings.TaxManage),
		})
		if err != nil {
			writeCommandError(w, r, log, "patch company settings", err)
			return
		}
		// The response is the updated policy (ADR 0038): no refetch is needed.
		dto := SettingsDto{
			TenantID: effTenant, Version: res.Version, Policy: res.Policy,
			Options: commercepolicy.Describe(), UpdatedByMembershipID: res.UpdatedBy.String(),
		}
		if !res.UpdatedAt.IsZero() {
			dto.UpdatedAt = &res.UpdatedAt
		}
		httpanswer.WriteJSON(w, http.StatusOK, dto)
	})
}

func handleListHistory(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		q := r.URL.Query()
		cursor, err := pagination.DecodeSequence(q.Get("cursor"), pagination.BindTenant(pagination.ListCompanySettingsHistory, effTenant)) // the history pages by version, not by a UUID
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidCursor, "invalid cursor")
			return
		}
		size, ok := httpanswer.PageSize(w, q.Get("page_size")) // the one rule of every list
		if !ok {
			return
		}
		page, err := a.Queries.ListHistory.Handle(r.Context(), query.ListHistoryQuery{
			TenantID: tenancy.ID(effTenant), Cursor: cursor, PageSize: size,
		})
		switch {
		case errors.Is(err, pagination.ErrInvalidCursor):
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidCursor, "invalid cursor")
			return
		case err != nil:
			log.ErrorContext(r.Context(), "list company settings history failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		items := make([]HistoryEntryDto, 0, len(page.Items))
		for _, e := range page.Items {
			items = append(items, HistoryEntryDto{
				Version: e.Version, Policy: e.Policy, ChangedKeys: e.ChangedKeys, Reason: e.Reason,
				ActorMembershipID: e.ActorMembershipID, ChangedBySupport: e.ImpersonatorOperatorID != "", ChangedAt: e.ChangedAt,
			})
		}
		httpanswer.WriteJSON(w, http.StatusOK, ListHistoryResponse{Items: items, HasMore: page.HasMore, NextCursor: page.NextCursor})
	})
}

func handleListGSTRates(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		size, ok := httpanswer.PageSize(w, r.URL.Query().Get("page_size"))
		if !ok {
			return
		}
		view, err := a.Queries.ListGSTRates.Handle(r.Context(), query.ListGSTRatesQuery{
			TenantID: tenancy.ID(effTenant), ActiveOnly: r.URL.Query().Get("active") == "true",
		})
		if err != nil {
			log.ErrorContext(r.Context(), "list gst rates failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		page := pagination.FirstPage(view.Items, size)
		items := make([]GSTRateDto, 0, len(page.Items))
		for _, rt := range page.Items {
			items = append(items, rateToDto(rt))
		}
		httpanswer.WriteJSON(w, http.StatusOK, ListGSTRatesResponse{PolicyVersion: view.PolicyVersion, Items: items, HasMore: page.HasMore})
	})
}

func handleCreateGSTRate(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		op := ""
		if c.Act != nil {
			op = c.Act.Sub
		}
		var req CreateGSTRateRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		if req.RateBps == nil {
			httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed,
				map[string][]string{"rate_bps": {commercepolicy.CodeRequired}})
			return
		}
		out, err := a.Commands.AddGSTRate.Handle(r.Context(), command.AddGSTRateCommand{
			TenantID: tenancy.ID(effTenant), RateBps: *req.RateBps, Label: req.Label, ConfirmedBy: req.ConfirmedBy,
			ConfirmedOn: req.ConfirmedOn, Reason: req.Reason,
			ActorMembershipID: memberid.ID(authn.ActorMembershipID(r.Context())), ImpersonatorOperatorID: op,
		})
		if err != nil {
			writeCommandError(w, r, log, "create gst rate", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, GSTRateChangedDto{GSTRateDto: rateToDto(out.Rate), PolicyVersion: out.PolicyVersion})
	})
}

func handlePatchGSTRate(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		op := ""
		if c.Act != nil {
			op = c.Act.Sub
		}
		rateID, ok := parsePathUUID(w, r, "rateId")
		if !ok {
			return
		}
		var req PatchGSTRateRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		out, err := a.Commands.UpdateGSTRate.Handle(r.Context(), command.UpdateGSTRateCommand{
			TenantID: tenancy.ID(effTenant), RateID: rateID.String(), Label: req.Label, ConfirmedBy: req.ConfirmedBy,
			ConfirmedOn: req.ConfirmedOn, Active: req.Active, Reason: req.Reason,
			ActorMembershipID: memberid.ID(authn.ActorMembershipID(r.Context())), ImpersonatorOperatorID: op,
		})
		if err != nil {
			writeCommandError(w, r, log, "patch gst rate", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, GSTRateChangedDto{GSTRateDto: rateToDto(out.Rate), PolicyVersion: out.PolicyVersion})
	})
}

func handleListScheduleClasses(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		status, ok := lifecycle.ParseStatusFilter(r.URL.Query().Get("status"))
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidStatusFilter, "status must be one of active, inactive, all")
			return
		}
		size, ok := httpanswer.PageSize(w, r.URL.Query().Get("page_size"))
		if !ok {
			return
		}
		view, err := a.Queries.ListScheduleClasses.Handle(r.Context(), query.ListScheduleClassesQuery{TenantID: tenancy.ID(effTenant), Status: status})
		if err != nil {
			log.ErrorContext(r.Context(), "list drug schedule classes failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		counts := view.Counts
		page := pagination.FirstPage(view.Items, size)
		httpanswer.WriteJSON(w, http.StatusOK, ScheduleClassesDto{PolicyVersion: view.PolicyVersion, Mode: view.Mode, Items: classesToDto(page.Items), HasMore: page.HasMore, StatusCounts: &counts})
	})
}

// scheduleActor reads the acting membership and any impersonating operator off
// the request; it writes 401 and returns false when the claims are missing.
func scheduleActor(w http.ResponseWriter, r *http.Request) (tenancy.ID, memberid.ID, string, bool) {
	effTenant, ok := authn.EffectiveTenantID(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
		return "", "", "", false
	}
	c, ok := authn.ClaimsFromContext(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
		return "", "", "", false
	}
	op := ""
	if c.Act != nil {
		op = c.Act.Sub
	}
	return tenancy.ID(effTenant), memberid.ID(authn.ActorMembershipID(r.Context())), op, true
}

func handleCreateScheduleClass(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, actor, op, ok := scheduleActor(w, r)
		if !ok {
			return
		}
		var req CreateScheduleClassRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		out, err := a.Commands.AddScheduleClass.Handle(r.Context(), command.AddScheduleClassCommand{
			TenantID: tid, Label: req.Label, PrescriptionSchedule: drugschedule.Schedule(req.PrescriptionSchedule), Reason: req.Reason, ActorMembershipID: actor, ImpersonatorOperatorID: op,
		})
		if err != nil {
			writeCommandError(w, r, log, "create drug schedule class", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, scheduleChangedDto(out))
	})
}

func handlePatchScheduleClass(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, actor, op, ok := scheduleActor(w, r)
		if !ok {
			return
		}
		classID, ok := parsePathUUID(w, r, "classId")
		if !ok {
			return
		}
		var req PatchScheduleClassRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		out, err := a.Commands.RenameScheduleClass.Handle(r.Context(), command.RenameScheduleClassCommand{
			TenantID: tid, ClassID: classID.String(), Label: req.Label, Reason: req.Reason,
			PrescriptionSchedule: (*drugschedule.Schedule)(req.PrescriptionSchedule),
			ActorMembershipID:    actor, ImpersonatorOperatorID: op,
		})
		if err != nil {
			writeCommandError(w, r, log, "patch drug schedule class", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, scheduleChangedDto(out))
	})
}

// handleChangeScheduleClassStatus serves POST .../deactivate (reactivate=false) and
// .../reactivate (reactivate=true). A class is never deleted (ADR 0073): both answer 200 with the
// class and the list, and repeating either changes nothing (no new policy version).
func handleChangeScheduleClassStatus(log *slog.Logger, a app.Application, reactivate bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, actor, op, ok := scheduleActor(w, r)
		if !ok {
			return
		}
		classID, ok := parsePathUUID(w, r, "classId")
		if !ok {
			return
		}
		var req ScheduleClassStatusRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		cmd := command.ChangeScheduleClassStatusCommand{
			TenantID: tid, ClassID: classID.String(), Reason: req.Reason, ActorMembershipID: actor, ImpersonatorOperatorID: op,
		}
		var out command.ScheduleClassResult
		var err error
		what := "deactivate drug schedule class"
		if reactivate {
			what = "reactivate drug schedule class"
			out, err = a.Commands.ReactivateScheduleClass.Handle(r.Context(), cmd)
		} else {
			out, err = a.Commands.DeactivateScheduleClass.Handle(r.Context(), cmd)
		}
		if err != nil {
			writeCommandError(w, r, log, what, err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, scheduleChangedDto(out))
	})
}

// ----- Helpers ---------------------------------------------------------------

// writeCommandError maps a command error to the wire: 409 for a stale version,
// 403 for a setting the caller may not change, 404 for an unknown rate, 422 with
// errors{field:[code]} for a refused value, 500 otherwise.
func writeCommandError(w http.ResponseWriter, r *http.Request, log *slog.Logger, what string, err error) {
	var vc *commercesettings.VersionConflictError
	var needTax *commercesettings.TaxManageRequiredError
	var needManage *commercesettings.ManageRequiredError
	switch {
	case errors.As(err, &vc):
		cur := vc.Current
		httpanswer.WriteJSON(w, http.StatusConflict, ErrorResponse{
			Type: httpanswer.ProblemType(ErrCodeSettingsVersionConflict), Title: http.StatusText(http.StatusConflict), Status: http.StatusConflict,
			Detail: "the settings changed since this form was loaded; reload and apply the change again",
			Error:  ErrCodeSettingsVersionConflict, Message: "the settings changed since this form was loaded; reload and apply the change again",
			CurrentVersion: &cur,
		})
	case errors.As(err, &needTax):
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeForbidden, "missing permission company_settings.tax.manage for: "+strings.Join(needTax.Keys, ", "))
	case errors.As(err, &needManage):
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeForbidden, "missing permission company_settings.manage for: "+strings.Join(needManage.Keys, ", "))
	case errors.Is(err, commercesettings.ErrGSTRateNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeNotFound, "gst rate not found")
	case errors.Is(err, commercesettings.ErrScheduleClassNameTaken):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeScheduleClassNameTaken, "an active drug schedule class already has this name; rename one of them first")
	case errors.Is(err, commercesettings.ErrScheduleClassNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeNotFound, "drug schedule class not found")
	case commercepolicy.Fields(err) != nil:
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed, commercepolicy.Fields(err))
	default:
		log.ErrorContext(r.Context(), what+" failed", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
	}
}

// flattenChanges turns {"expiry": {"stop_months_before": 2}} into the registry
// keys {"expiry.stop_months_before": 2}.
func flattenChanges(in Changes) commercepolicy.Changes {
	out := commercepolicy.Changes{}
	for group, kv := range in {
		for name, raw := range kv {
			out[group+"."+name] = raw
		}
	}
	return out
}

func settingsViewToDto(v *query.SettingsView) SettingsDto {
	return SettingsDto{
		TenantID: v.TenantID, Version: v.Version, Policy: v.Policy, Options: v.Options,
		UpdatedAt: v.UpdatedAt, UpdatedByMembershipID: v.UpdatedBy,
	}
}

func classesToDto(in []commercepolicy.ScheduleClass) []ScheduleClassDto {
	out := make([]ScheduleClassDto, 0, len(in))
	for _, c := range in {
		out = append(out, ScheduleClassDto{ID: c.ID, Label: c.Label, Active: c.Active, PrescriptionSchedule: string(c.PrescriptionSchedule)})
	}
	return out
}

func scheduleChangedDto(r command.ScheduleClassResult) ScheduleClassesDto {
	dto := ScheduleClassesDto{PolicyVersion: r.PolicyVersion, Items: classesToDto(r.Items)}
	if r.Class.ID != "" {
		c := classesToDto([]commercepolicy.ScheduleClass{r.Class})[0]
		dto.Class = &c
	}
	return dto
}

func rateToDto(r commercepolicy.GSTRate) GSTRateDto {
	return GSTRateDto{ID: r.ID, RateBps: r.RateBps, Label: r.Label, ConfirmedBy: r.ConfirmedBy, ConfirmedOn: r.ConfirmedOn, Active: r.Active}
}

// parsePathUUID extracts and validates a UUID path value; it writes 400 and
// returns false on bad input.
func parsePathUUID(w http.ResponseWriter, r *http.Request, name string) (uuid.UUID, bool) {
	raw := r.PathValue(name)
	canon, ok := authn.CanonicalID(raw)
	if ok {
		if id, err := uuid.Parse(canon); err == nil {
			return id, true
		}
	}
	httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidID, name+" path parameter must be a UUID")
	return uuid.Nil, false
}
