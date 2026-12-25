package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/app"
	"github.com/leadkart/leadkart-go/internal/people/app/command"
	"github.com/leadkart/leadkart-go/internal/people/app/query"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
	"github.com/leadkart/leadkart-go/internal/people/domain/correction"
	"github.com/leadkart/leadkart-go/internal/people/domain/holiday"
	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"
)

// AddRoutes registers the people routes. A member reads their own attendance and leave with no
// permission. Anyone who records or reads attendance reads the workday rules and holidays; only
// people.configure changes them.
func AddRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator, exporter *tablehttp.Exporter, requests tablehttp.Requester) {
	if verifier == nil || stampValidator == nil {
		return
	}
	p := permission.IdentityPermissions.People
	read := authn.RequireAnyPermission(verifier, stampValidator,
		p.Attendance.Record, p.Attendance.ReadTeam, p.Attendance.ReadAll, p.Attendance.Manage, p.Configure)
	configure := authn.RequirePermission(verifier, stampValidator, p.Configure)

	record := authn.RequirePermission(verifier, stampValidator, p.Attendance.Record)
	// Own attendance needs no permission; the handlers narrow everyone else's by scope.
	// Outside an operator scope: an ungated read may not honour X-Tenant-Id.
	signedIn := authn.RequireFreshStamp(verifier, stampValidator)
	mux.Handle("GET /api/v1/people/attendance-days/me", authn.RejectTenantScope(signedIn(handleToday(log, a))))
	mux.Handle("POST /api/v1/people/attendance-day-starts", record(handleStartDay(log, a)))
	mux.Handle("POST /api/v1/people/attendance-day-ends", record(handleEndDay(log, a)))
	mux.Handle("GET /api/v1/people/attendance-days", authn.RejectTenantScope(signedIn(handleListDays(log, a))))
	mux.Handle("GET /api/v1/people/attendance-days/{dayId}", authn.RejectTenantScope(signedIn(handleGetDay(log, a))))

	team := authn.RequireAnyPermission(verifier, stampValidator, p.Attendance.ReadTeam, p.Attendance.ReadAll)
	file := authn.RequireAnyPermission(verifier, stampValidator, p.Attendance.Record, p.Attendance.Manage, p.Attendance.ManageAll)
	decide := authn.RequireAnyPermission(verifier, stampValidator, p.Attendance.Manage, p.Attendance.ManageAll)
	mux.Handle("POST /api/v1/people/attendance-corrections", file(handleRequestCorrection(log, a)))
	mux.Handle("GET /api/v1/people/attendance-corrections", authn.RejectTenantScope(signedIn(handleListCorrections(log, a))))
	mux.Handle("GET /api/v1/people/attendance-corrections/{correctionId}", authn.RejectTenantScope(signedIn(handleGetCorrection(log, a))))
	mux.Handle("POST /api/v1/people/attendance-corrections/{correctionId}/approve", decide(handleApproveCorrection(log, a)))
	mux.Handle("POST /api/v1/people/attendance-corrections/{correctionId}/reject", decide(handleRejectCorrection(log, a)))
	mux.Handle("POST /api/v1/people/attendance-corrections/{correctionId}/cancel", record(handleCancelCorrection(log, a)))
	mux.Handle("GET /api/v1/people/attendance-registers", team(handleDayRegister(log, a)))
	mux.Handle("GET /api/v1/people/attendance-month-summaries", authn.RejectTenantScope(signedIn(handleMonthRegister(log, a))))
	mux.Handle("GET /api/v1/people/sign-ins", authn.RejectTenantScope(signedIn(handleListSignIns(log, a))))

	addLeaveRoutes(mux, log, a, verifier, stampValidator)
	addReportRoutes(mux, log, a, verifier, stampValidator)
	addReviewRoutes(mux, log, a, verifier, stampValidator)
	addExportRoutes(mux, log, a, verifier, stampValidator, exporter, requests)

	mux.Handle("GET /api/v1/people/workday-rules", read(handleGetPolicy(log, a)))
	mux.Handle("PATCH /api/v1/people/workday-rules", configure(handlePatchPolicy(log, a)))
	mux.Handle("GET /api/v1/people/holidays", read(handleListHolidays(log, a)))
	mux.Handle("POST /api/v1/people/holidays", configure(handleCreateHoliday(log, a)))
	mux.Handle("PATCH /api/v1/people/holidays/{holidayId}", configure(handleRenameHoliday(log, a)))
	mux.Handle("POST /api/v1/people/holidays/{holidayId}/deactivate", configure(handleDeactivateHoliday(log, a)))
	mux.Handle("POST /api/v1/people/holidays/{holidayId}/reactivate", configure(handleReactivateHoliday(log, a)))
}

func addLeaveRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator) {
	p := permission.IdentityPermissions.People
	configure := authn.RequirePermission(verifier, stampValidator, p.Configure)
	read := authn.RequireAnyPermission(verifier, stampValidator,
		p.Leave.Apply, p.Leave.ReadTeam, p.Leave.ReadAll, p.Leave.Approve, p.Leave.ApproveAll, p.Configure)
	apply := authn.RequirePermission(verifier, stampValidator, p.Leave.Apply)
	cancel := authn.RequireAnyPermission(verifier, stampValidator, p.Leave.Apply, p.Leave.Approve, p.Leave.ApproveAll)
	decide := authn.RequireAnyPermission(verifier, stampValidator, p.Leave.Approve, p.Leave.ApproveAll)
	team := authn.RequireAnyPermission(verifier, stampValidator, p.Leave.ReadTeam, p.Leave.ReadAll)
	// Own leave needs no permission (the leave types name it); the handlers narrow everyone else's by
	// scope. Outside an operator scope: an ungated read may not honour X-Tenant-Id.
	signedIn := authn.RequireFreshStamp(verifier, stampValidator)

	mux.Handle("GET /api/v1/people/leave-types", authn.RejectTenantScope(signedIn(handleListLeaveTypes(log, a))))
	mux.Handle("POST /api/v1/people/leave-types", configure(handleCreateLeaveType(log, a)))
	mux.Handle("PATCH /api/v1/people/leave-types/{leaveTypeId}", configure(handlePatchLeaveType(log, a)))
	mux.Handle("POST /api/v1/people/leave-types/{leaveTypeId}/deactivate", configure(handleDeactivateLeaveType(log, a)))
	mux.Handle("POST /api/v1/people/leave-types/{leaveTypeId}/reactivate", configure(handleReactivateLeaveType(log, a)))

	mux.Handle("GET /api/v1/people/leave-previews", read(handlePreviewLeave(log, a)))
	mux.Handle("POST /api/v1/people/leave-requests", apply(handleApplyLeave(log, a)))
	mux.Handle("GET /api/v1/people/leave-requests", authn.RejectTenantScope(signedIn(handleListLeaveRequests(log, a))))
	mux.Handle("GET /api/v1/people/leave-requests/{requestId}", authn.RejectTenantScope(signedIn(handleGetLeaveRequest(log, a))))
	mux.Handle("POST /api/v1/people/leave-requests/{requestId}/approve", decide(handleApproveLeave(log, a)))
	mux.Handle("POST /api/v1/people/leave-requests/{requestId}/reject", decide(handleRejectLeave(log, a)))
	mux.Handle("POST /api/v1/people/leave-requests/{requestId}/cancel", cancel(handleCancelLeave(log, a)))
	mux.Handle("GET /api/v1/people/leave-balances", authn.RejectTenantScope(signedIn(handleLeaveBalances(log, a))))
	mux.Handle("POST /api/v1/people/leave-adjustments", configure(handleAdjustLeave(log, a)))
	mux.Handle("GET /api/v1/people/leave-balance-registers", team(handleBalanceRegister(log, a)))
}

// handle runs fn for the caller's effective company.
func handle(fn func(w http.ResponseWriter, r *http.Request, tenantID tenancy.ID)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		fn(w, r, tenancy.ID(tid))
	})
}

func readPolicy(ctx context.Context, a app.Application, tid tenancy.ID) (WorkdayPolicyDto, error) {
	v, err := a.Queries.GetWorkdayPolicy.Handle(ctx, tid)
	if err != nil {
		return WorkdayPolicyDto{}, err
	}
	return WorkdayPolicyDto(v), nil
}

func handleGetPolicy(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		dto, err := readPolicy(r.Context(), a, tid)
		if err != nil {
			answerError(w, r, log, "get workday policy", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, dto)
	})
}

func handlePatchPolicy(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		var req PatchWorkdayPolicyRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		if req.ExpectedVersion == nil {
			writeFieldError(w, "expected_version", "required")
			return
		}
		changes := workdaypolicy.Changes{
			WorkStartMinute: req.WorkStartMinute, LateGraceMinutes: req.LateGraceMinutes,
			HalfDayMinMinutes: req.HalfDayMinMinutes, FullDayMinMinutes: req.FullDayMinMinutes,
			SaturdayOffWeeks: req.SaturdayOffWeeks, LeaveYearStartMonth: req.LeaveYearStartMonth,
			ReportMode: (*workdaypolicy.ReportMode)(req.ReportMode), ReportDueMinute: req.ReportDueMinute,
		}
		if req.WeeklyOffWeekdays != nil {
			days := make([]time.Weekday, len(*req.WeeklyOffWeekdays))
			for i, d := range *req.WeeklyOffWeekdays {
				days[i] = time.Weekday(d)
			}
			changes.WeeklyOffWeekdays = &days
		}
		err := a.Commands.ChangeWorkdayPolicy.Handle(r.Context(), command.ChangeWorkdayPolicyCommand{
			TenantID: tid, ExpectedVersion: *req.ExpectedVersion, Changes: changes,
		})
		httpanswer.Answer(w, r, httpanswer.Mutation[WorkdayPolicyDto]{
			Log: log, What: "read workday policy after write", Status: http.StatusOK, Err: err,
			MapErr:    func(w http.ResponseWriter, err error) { answerError(w, r, log, "patch workday policy", err) },
			Read:      func(ctx context.Context) (WorkdayPolicyDto, error) { return readPolicy(ctx, a, tid) },
			WriteJSON: httpanswer.WriteJSON,
		})
	})
}

func handleListHolidays(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		year := 0
		if raw := r.URL.Query().Get("year"); raw != "" {
			y, err := strconv.Atoi(raw)
			if err != nil || y < 2000 || y > 2100 {
				httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "year must be between 2000 and 2100")
				return
			}
			year = y
		}
		size, ok := httpanswer.PageSize(w, r.URL.Query().Get("page_size"))
		if !ok {
			return
		}
		days, err := a.Queries.ListHolidays.Handle(r.Context(), query.ListHolidaysQuery{TenantID: tid, Year: year})
		if err != nil {
			answerError(w, r, log, "list holidays", err)
			return
		}
		page := pagination.FirstPage(days, size)
		items := make([]HolidayDto, 0, len(page.Items))
		for _, d := range page.Items {
			items = append(items, HolidayDto{
				ID: d.ID, OnDate: d.OnDate.Format(time.DateOnly), Name: d.Name, Kind: d.Kind,
				Active: d.Active, DeactivationReason: d.DeactivationReason,
			})
		}
		httpanswer.WriteJSON(w, http.StatusOK, ListHolidaysResponse{Items: items, HasMore: page.HasMore})
	})
}

func handleCreateHoliday(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		var req CreateHolidayRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		onDate, err := time.Parse(time.DateOnly, req.OnDate)
		if err != nil {
			writeFieldError(w, "on_date", "invalid")
			return
		}
		id, err := a.Commands.AddHoliday.Handle(r.Context(), command.AddHolidayCommand{
			TenantID: tid, OnDate: onDate, Name: req.Name, Kind: holiday.Kind(req.Kind),
		})
		if err != nil {
			answerError(w, r, log, "create holiday", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, CreatedHolidayResponse{ID: string(id)})
	})
}

// holidayID reads the path id; anything that is not a UUID is answered and refused.
func holidayID(w http.ResponseWriter, r *http.Request) (holiday.ID, bool) {
	if canon, ok := authn.CanonicalID(r.PathValue("holidayId")); ok {
		if id, err := uuid.Parse(canon); err == nil {
			return holiday.ID(id.String()), true
		}
	}
	httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidID, "holidayId path parameter must be a UUID")
	return "", false
}

func noContent(w http.ResponseWriter, r *http.Request, log *slog.Logger, what string, err error) {
	if err != nil {
		answerError(w, r, log, what, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func handleRenameHoliday(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		id, ok := holidayID(w, r)
		var req RenameHolidayRequest
		if !ok || !decodeStrict(w, r, &req) {
			return
		}
		noContent(w, r, log, "rename holiday", a.Commands.RenameHoliday.Handle(r.Context(),
			command.RenameHolidayCommand{TenantID: tid, ID: id, Name: req.Name}))
	})
}

func handleDeactivateHoliday(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		id, ok := holidayID(w, r)
		var req DeactivateHolidayRequest
		if !ok || !decodeStrict(w, r, &req) {
			return
		}
		noContent(w, r, log, "deactivate holiday", a.Commands.DeactivateHoliday.Handle(r.Context(),
			command.DeactivateHolidayCommand{TenantID: tid, ID: id, Reason: req.Reason}))
	})
}

func handleReactivateHoliday(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		id, ok := holidayID(w, r)
		if !ok {
			return
		}
		noContent(w, r, log, "reactivate holiday", a.Commands.ReactivateHoliday.Handle(r.Context(),
			command.ReactivateHolidayCommand{TenantID: tid, ID: id}))
	})
}

func writeFieldError(w http.ResponseWriter, field, code string) {
	httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed, map[string][]string{field: {code}})
}

// answerError maps a domain refusal to the wire; anything else is a logged 500.
func answerError(w http.ResponseWriter, r *http.Request, log *slog.Logger, what string, err error) {
	var outOfRange workdaypolicy.OutOfRangeError
	switch {
	case errors.Is(err, workdaypolicy.ErrVersionConflict):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeVersionConflict,
			"the settings changed since this form was loaded; reload and apply the change again")
	case errors.As(err, &outOfRange):
		writeFieldError(w, outOfRange.Field, "out_of_range")
	case errors.Is(err, workdaypolicy.ErrNoWorkingDay):
		writeFieldError(w, "weekly_off_weekdays", "no_working_day")
	case errors.Is(err, attendance.ErrAlreadyStarted):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeDayAlreadyStarted, "today is already started")
	case errors.Is(err, attendance.ErrNotStarted):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeDayNotStarted, "there is no started day to end")
	case errors.Is(err, attendance.ErrAlreadyEnded):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeDayAlreadyEnded, "the day is already ended")
	case errors.Is(err, attendance.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeDayNotFound, "day not found")
	case errors.Is(err, attendance.ErrNote):
		writeFieldError(w, "note", "too_long")
	case errors.Is(err, attendance.ErrEndBeforeStart):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeEndBeforeStart, "the day would end before it starts")
	case errors.Is(err, query.ErrTooManyMembers):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeTooManyMembers, "narrow the filters")
	default:
		if answerHolidayError(w, err) || answerCorrectionError(w, err) || answerLeaveError(w, err) || answerReportError(w, err) || answerReviewError(w, err) {
			return
		}
		log.ErrorContext(r.Context(), what+" failed", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
	}
}

// answerHolidayError writes a holiday refusal and reports whether err was one.
func answerHolidayError(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, holiday.ErrDateTaken):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeHolidayDateTaken, "this date already has a holiday")
	case errors.Is(err, holiday.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeHolidayNotFound, "holiday not found")
	case errors.Is(err, holiday.ErrName):
		writeFieldError(w, "name", "invalid")
	case errors.Is(err, holiday.ErrKind):
		writeFieldError(w, "kind", "invalid")
	case errors.Is(err, holiday.ErrReason):
		writeFieldError(w, "reason", "invalid")
	default:
		return false
	}
	return true
}

// answerCorrectionError writes a correction refusal and reports whether err was one.
func answerCorrectionError(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, correction.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeCorrectionNotFound, "correction not found")
	case errors.Is(err, correction.ErrPending):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeCorrectionPending, "a correction of this day is already waiting")
	case errors.Is(err, correction.ErrNotPending):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeCorrectionNotPending, "the correction is already decided")
	case errors.Is(err, correction.ErrSelfDecision):
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeSelfDecision, "nobody decides their own correction")
	case errors.Is(err, correction.ErrOutsideWindow):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeOutsideCorrectionWindow, "only the last 31 days can be corrected")
	case errors.Is(err, correction.ErrNoTimes):
		writeFieldError(w, "started_at", "required")
	case errors.Is(err, correction.ErrStartTime):
		writeFieldError(w, "started_at", "invalid")
	case errors.Is(err, correction.ErrEndTime):
		writeFieldError(w, "ended_at", "invalid")
	case errors.Is(err, correction.ErrReason):
		writeFieldError(w, "reason", "invalid")
	default:
		return false
	}
	return true
}
