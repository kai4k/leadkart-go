package ports

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/app"
	"github.com/leadkart/leadkart-go/internal/people/app/command"
	"github.com/leadkart/leadkart-go/internal/people/app/query"
	"github.com/leadkart/leadkart-go/internal/people/domain/leavetype"
)

func leaveTypeDtos(types []query.LeaveTypeView) []LeaveTypeDto {
	out := make([]LeaveTypeDto, 0, len(types))
	for _, t := range types {
		out = append(out, LeaveTypeDto{
			ID: string(t.ID), Code: t.Code, Name: t.Name, Paid: t.Paid, Unlimited: t.Unlimited,
			YearlyQuotaHalfDays: t.YearlyQuotaHalfDays, CarryForwardMaxHalfDays: t.CarryForwardMaxHalfDays,
			HalfDayAllowed: t.HalfDayAllowed, Active: t.Active,
		})
	}
	return out
}

func leaveTypeID(w http.ResponseWriter, r *http.Request) (leavetype.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("leaveTypeId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidID, "leaveTypeId path parameter must be a UUID")
	}
	return leavetype.ID(id), ok
}

func handleListLeaveTypes(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		size, ok := httpanswer.PageSize(w, r.URL.Query().Get("page_size"))
		if !ok {
			return
		}
		types, err := a.Queries.ListLeaveTypes.Handle(r.Context(), query.ListLeaveTypesQuery{
			TenantID: tid, ActiveOnly: r.URL.Query().Get("active") == "true",
		})
		if err != nil {
			answerError(w, r, log, "list leave types", err)
			return
		}
		page := pagination.FirstPage(types, size)
		httpanswer.WriteJSON(w, http.StatusOK, ListLeaveTypesResponse{Items: leaveTypeDtos(page.Items), HasMore: page.HasMore})
	})
}

func handleCreateLeaveType(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		var req CreateLeaveTypeRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		id, err := a.Commands.AddLeaveType.Handle(r.Context(), command.AddLeaveTypeCommand{TenantID: tid, Rules: leavetype.Rules(req)})
		if err != nil {
			answerError(w, r, log, "create leave type", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, CreatedLeaveTypeResponse{ID: string(id)})
	})
}

// set overwrites dst when the request carried the field.
func set[T any](dst, src *T) {
	if src != nil {
		*dst = *src
	}
}

func handlePatchLeaveType(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		id, ok := leaveTypeID(w, r)
		var req PatchLeaveTypeRequest
		if !ok || !decodeStrict(w, r, &req) {
			return
		}
		noContent(w, r, log, "change leave type", a.Commands.ChangeLeaveType.Handle(r.Context(), command.ChangeLeaveTypeCommand{
			TenantID: tid, ID: id, Edit: func(rules leavetype.Rules) leavetype.Rules {
				set(&rules.Code, req.Code)
				set(&rules.Name, req.Name)
				set(&rules.Paid, req.Paid)
				set(&rules.Unlimited, req.Unlimited)
				set(&rules.YearlyQuotaHalfDays, req.YearlyQuotaHalfDays)
				set(&rules.CarryForwardMaxHalfDays, req.CarryForwardMaxHalfDays)
				set(&rules.HalfDayAllowed, req.HalfDayAllowed)
				return rules
			},
		}))
	})
}

func leaveTypeSwitch(log *slog.Logger, what string, write func(context.Context, command.LeaveTypeCommand) error) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		id, ok := leaveTypeID(w, r)
		if !ok {
			return
		}
		noContent(w, r, log, what, write(r.Context(), command.LeaveTypeCommand{TenantID: tid, ID: id}))
	})
}

func handleDeactivateLeaveType(log *slog.Logger, a app.Application) http.Handler {
	return leaveTypeSwitch(log, "deactivate leave type", func(ctx context.Context, c command.LeaveTypeCommand) error {
		return a.Commands.DeactivateLeaveType.Handle(ctx, c)
	})
}

func handleReactivateLeaveType(log *slog.Logger, a app.Application) http.Handler {
	return leaveTypeSwitch(log, "reactivate leave type", func(ctx context.Context, c command.LeaveTypeCommand) error {
		return a.Commands.ReactivateLeaveType.Handle(ctx, c)
	})
}
