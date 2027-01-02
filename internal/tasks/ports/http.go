package ports

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/tasks/app"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/app/query"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// AddRoutes registers Tasks HTTP handlers on mux per Mat Ryer 2024
// canon.
//
// Routes registered here (all under /api/v1/tasks/):
//
//	POST   /api/v1/tasks/work-items                       create manual task
//	GET    /api/v1/tasks/work-items                       cursor-paginated list
//	GET    /api/v1/tasks/work-items/dashboard             per-membership / team counts
//	GET    /api/v1/tasks/work-items/{workItemId}          single task read
//	POST   /api/v1/tasks/work-items/{workItemId}/start    flip → in_progress
//	POST   /api/v1/tasks/work-items/{workItemId}/complete terminal complete
//	POST   /api/v1/tasks/work-items/{workItemId}/cancel   terminal cancel
//	POST   /api/v1/tasks/work-items/{workItemId}/reassign hierarchy-gated reassign
//	POST   /api/v1/tasks/work-items/{workItemId}/submit   send to the reviewer
//	POST   /api/v1/tasks/work-items/{workItemId}/approve  complete reviewed work
//	POST   /api/v1/tasks/work-items/{workItemId}/return   send back with a comment
//	GET    /api/v1/tasks/work-items/{workItemId}/reviews  review history
//	POST   /api/v1/tasks/series                           create a recurring task
//	GET    /api/v1/tasks/series                           cursor-paginated list
//	GET    /api/v1/tasks/series/{seriesId}                single series read
//	PATCH  /api/v1/tasks/series/{seriesId}                change it
//	POST   /api/v1/tasks/series/{seriesId}/pause|resume   stop or restart it
//
// Per-handler permission gates (ADR 0036 closed-set catalog):
//
//	read:     tasks.work_items.read
//	manage:   tasks.work_items.manage (create, start, complete, cancel)
//	reassign: tasks.work_items.reassign
//
// "Only my tasks" filter is enforced INLINE — callers WITHOUT
// tasks.work_items.read_all see a SelfFilter-narrowed list.
func AddRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator) {
	if verifier == nil || stampValidator == nil {
		return
	}
	read := authn.RequirePermission(verifier, stampValidator, permission.IdentityPermissions.Tasks.WorkItems.Read)
	manage := authn.RequirePermission(verifier, stampValidator, permission.IdentityPermissions.Tasks.WorkItems.Manage)
	reassign := authn.RequirePermission(verifier, stampValidator, permission.IdentityPermissions.Tasks.WorkItems.Reassign)
	// Own tasks need no permission; the handlers narrow everyone else's by scope.
	// Outside an operator scope: an ungated read may not honour X-Tenant-Id.
	signedIn := authn.RequireFreshStamp(verifier, stampValidator)

	mux.Handle("POST /api/v1/tasks/series", manage(handleCreateSeries(log, a)))
	mux.Handle("GET /api/v1/tasks/series", authn.RejectTenantScope(signedIn(handleListSeries(log, a))))
	mux.Handle("GET /api/v1/tasks/series/{seriesId}", authn.RejectTenantScope(signedIn(handleGetSeries(log, a))))
	mux.Handle("PATCH /api/v1/tasks/series/{seriesId}", manage(handleChangeSeries(log, a)))
	mux.Handle("POST /api/v1/tasks/series/{seriesId}/pause", manage(handleSetSeriesActive(log, a, false)))
	mux.Handle("POST /api/v1/tasks/series/{seriesId}/resume", manage(handleSetSeriesActive(log, a, true)))
	mux.Handle("POST /api/v1/tasks/work-items", manage(handleCreateWorkItem(log, a)))
	mux.Handle("GET /api/v1/tasks/work-items", authn.RejectTenantScope(signedIn(handleListWorkItems(log, a))))
	mux.Handle("GET /api/v1/tasks/work-items/dashboard", authn.RejectTenantScope(signedIn(handleDashboard(log, a))))
	mux.Handle("GET /api/v1/tasks/work-items/handover-summary", read(handleHandoverSummary(log, a)))
	mux.Handle("POST /api/v1/tasks/work-items/bulk-reassign", reassign(handleBulkReassignWorkItems(log, a)))
	mux.Handle("GET /api/v1/tasks/work-items/{workItemId}", authn.RejectTenantScope(signedIn(handleGetWorkItem(log, a))))
	mux.Handle("GET /api/v1/tasks/work-items/{workItemId}/assignments", authn.RejectTenantScope(signedIn(handleListWorkItemAssignments(log, a))))
	mux.Handle("POST /api/v1/tasks/work-items/{workItemId}/start", manage(handleStartWorkItem(log, a)))
	mux.Handle("POST /api/v1/tasks/work-items/{workItemId}/complete", manage(handleCompleteWorkItem(log, a)))
	mux.Handle("POST /api/v1/tasks/work-items/{workItemId}/cancel", manage(handleCancelWorkItem(log, a)))
	mux.Handle("POST /api/v1/tasks/work-items/{workItemId}/reassign", reassign(handleReassignWorkItem(log, a)))
	mux.Handle("POST /api/v1/tasks/work-items/{workItemId}/submit", manage(handleSubmitWorkItem(log, a)))
	mux.Handle("POST /api/v1/tasks/work-items/{workItemId}/approve",
		read(handleReviewDecision(log, a, "approve work item", a.Commands.ApproveWorkItem)))
	mux.Handle("POST /api/v1/tasks/work-items/{workItemId}/return",
		read(handleReviewDecision(log, a, "return work item", a.Commands.ReturnWorkItem)))
	mux.Handle("GET /api/v1/tasks/work-items/{workItemId}/reviews", authn.RejectTenantScope(signedIn(handleGetWorkItemReviews(log, a))))
}

// ----- Handlers -------------------------------------------------------------

func handleCreateWorkItem(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := seriesCallerOr(w, r, log, a)
		if !ok {
			return
		}
		var req CreateWorkItemRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		taskType, err := workitem.ParseType(req.Type)
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidType, err.Error())
			return
		}
		priority, err := workitem.ParsePriority(req.Priority)
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidPriority, err.Error())
			return
		}
		assignedTo, ok := authn.CanonicalID(req.AssignedToMembershipID)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidMembershipID, "assigned_to_membership_id must be a UUID")
			return
		}
		targets, ok := targetsOr500(w, r, log, a)
		if !ok {
			return
		}
		if !targets.MayAssignTo(assignedTo) {
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeAssigneeNotEligible, errAssigneeOutOfReach)
			return
		}
		var batchID string
		if req.BatchID != "" {
			if batchID, ok = authn.CanonicalID(req.BatchID); !ok {
				httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "batch_id must be a UUID")
				return
			}
		}
		if req.DueAt.IsZero() {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidDueAt, "due_at required")
			return
		}
		var reviewerID string
		if req.ReviewerMembershipID != "" {
			if reviewerID, ok = authn.CanonicalID(req.ReviewerMembershipID); !ok {
				httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidMembershipID, "reviewer_membership_id must be a UUID")
				return
			}
		}
		out, err := a.Commands.CreateWorkItem.Handle(r.Context(), command.CreateWorkItemCommand{
			TenantID:               c.tenantID,
			Type:                   taskType,
			Priority:               priority,
			Title:                  req.Title,
			Description:            req.Description,
			AssignedToMembershipID: assignedTo,
			AssignedByMembershipID: c.member,
			BatchID:                batchID,
			DueAt:                  req.DueAt,
			ReviewRequired:         req.ReviewRequired,
			ReviewerMembershipID:   reviewerID,
			RemindBeforeMinutes:    req.RemindBeforeMinutes,
		})
		if status, code, ok := reviewErrorCode(err); ok {
			httpanswer.WriteProblem(w, status, code, err.Error())
			return
		}
		switch {
		case errors.Is(err, command.ErrInvalidAssignee):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeAssigneeInactive,
				"assignee membership has left this tenant")
			return
		case err != nil && errors.Is(err, workitem.ErrInvalid):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeInvalidBody, err.Error())
			return
		case err != nil:
			log.ErrorContext(r.Context(), "tasks: create work item", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, CreateWorkItemResponse{WorkItemID: out.WorkItemID.String()})
	})
}

func handleListWorkItems(log *slog.Logger, a app.Application) http.Handler {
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
		params := r.URL.Query()
		opt, err := workItemsSpec.ParseSortQueryFor(params.Get("box"), params)
		if err != nil {
			writeListProblem(w, log, r, err)
			return
		}
		cursor, err := pagination.DecodeFor(params.Get("cursor"), pagination.BindTenant(pagination.ListTasksWorkItems, tid), opt.Sort.String(), opt.Kind)
		if err != nil {
			writeListProblem(w, log, r, err)
			return
		}
		pageSize, ok := httpanswer.PageSize(w, params.Get("page_size"))
		if !ok {
			return
		}
		filter, err := parseListFilter(params)
		if err != nil {
			writeListProblem(w, log, r, err)
			return
		}
		filter.Order = opt.Sort.String()
		if filter.ToReview {
			// the box is always the caller's own queue
			if filter.Reviewer, ok = authn.CanonicalID(c.MembershipID); !ok {
				filter.Reviewer = noMember
			}
		}

		// The caller's scope (ADR 0076 section 2.3): own, team or all.
		scope, ok := scopeOr500(w, r, log, a)
		if !ok {
			return
		}
		selfFilter := scopeMembers(scope)
		if err := addTeam(r.Context(), a.Team, tenancy.ID(effTenant), params, &filter); err != nil {
			writeListProblem(w, log, r, err)
			return
		}
		alsoBy := ""
		if selfFilter != nil {
			alsoBy, _ = authn.CanonicalID(c.MembershipID)
		}

		page, err := a.Queries.ListWorkItems.Handle(r.Context(), query.ListWorkItemsQuery{
			TenantID: tid, Cursor: cursor, PageSize: pageSize, Filter: filter, SelfFilter: selfFilter, AlsoAssignedBy: alsoBy,
		})
		if err != nil {
			log.ErrorContext(r.Context(), "tasks: list work items", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		out := ListWorkItemsResponse{
			Items:      make([]WorkItemDto, 0, len(page.Items)),
			HasMore:    page.HasMore,
			NextCursor: page.NextCursor,
			Sort:       opt.Sort.String(),
		}
		for _, w := range page.Items {
			out.Items = append(out.Items, workItemToDto(w))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

func handleGetWorkItem(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenancy.ID(effTenant)
		id, ok := parseWorkItemID(w, r)
		if !ok {
			return
		}
		dto, err := readWorkItemDto(r.Context(), a, tid, id)
		switch {
		case errors.Is(err, query.ErrWorkItemNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeWorkItemNotFound, "")
			return
		case err != nil:
			log.ErrorContext(r.Context(), "tasks: get work item", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, dto)
	})
}

// readWorkItemDto is the single-work-item read shared by GET /tasks/work-items/{id}
// and every work-item write's answer (ADR 0074), under the caller's scope: a work item outside it
// is query.ErrWorkItemNotFound, exactly as one that does not exist (ADR 0076 V10).
func readWorkItemDto(ctx context.Context, a app.Application, tid tenancy.ID, id workitem.ID) (WorkItemDto, error) {
	scope, err := resolveScope(ctx, a)
	if err != nil {
		return WorkItemDto{}, err
	}
	got, err := a.Queries.GetWorkItem.Handle(ctx, query.GetWorkItemQuery{TenantID: tid, WorkItemID: id})
	if err != nil {
		return WorkItemDto{}, err
	}
	caller := ""
	if c, ok := authn.ClaimsFromContext(ctx); ok {
		caller = c.MembershipID
	}
	if !visible(scope, caller, *got) {
		return WorkItemDto{}, query.ErrWorkItemNotFound
	}
	return workItemToDto(*got), nil
}

func handleStartWorkItem(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenancy.ID(effTenant)
		id, ok := parseWorkItemID(w, r)
		if !ok {
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		vis, ok := visibilityOr500(w, r, log, a, c.MembershipID)
		if !ok {
			return
		}
		err := a.Commands.StartWorkItem.Handle(r.Context(), command.StartWorkItemCommand{
			TenantID: tid, WorkItemID: id, ActorID: c.MembershipID, OnlyVisibleTo: vis,
		})
		writeWorkItemResult(w, log, r, a, tid, id, "start work item", err)
	})
}

func handleCompleteWorkItem(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenancy.ID(effTenant)
		id, ok := parseWorkItemID(w, r)
		if !ok {
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		vis, ok := visibilityOr500(w, r, log, a, c.MembershipID)
		if !ok {
			return
		}
		err := a.Commands.CompleteWorkItem.Handle(r.Context(), command.CompleteWorkItemCommand{
			TenantID: tid, WorkItemID: id, ActorID: c.MembershipID, OnlyVisibleTo: vis,
		})
		writeWorkItemResult(w, log, r, a, tid, id, "complete work item", err)
	})
}

func handleCancelWorkItem(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenancy.ID(effTenant)
		id, ok := parseWorkItemID(w, r)
		if !ok {
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		var req CancelWorkItemRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		// 400 body, then 404 scope, then 422 input (ADR 0076 W2): the command answers the last two in
		// that order, inside its transaction (W8)
		vis, ok := visibilityOr500(w, r, log, a, c.MembershipID)
		if !ok {
			return
		}
		err := a.Commands.CancelWorkItem.Handle(r.Context(), command.CancelWorkItemCommand{
			TenantID: tid, WorkItemID: id, ActorID: c.MembershipID, Reason: req.Reason, OnlyVisibleTo: vis,
		})
		if errors.Is(err, command.ErrReasonRequired) {
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeReasonRequired, "reason is required for cancel")
			return
		}
		writeWorkItemResult(w, log, r, a, tid, id, "cancel work item", err)
	})
}

func handleReassignWorkItem(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenancy.ID(effTenant)
		id, ok := parseWorkItemID(w, r)
		if !ok {
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		var req ReassignWorkItemRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		newAssignee, ok := authn.CanonicalID(req.NewAssigneeMembershipID)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidMembershipID, "new_assignee_membership_id must be a UUID")
			return
		}
		scope, ok := scopeOr500(w, r, log, a)
		if !ok {
			return
		}
		targets, ok := targetsOr500(w, r, log, a)
		if !ok {
			return
		}
		err := a.Commands.ReassignWorkItem.Handle(r.Context(), command.ReassignWorkItemCommand{
			TenantID: tid, WorkItemID: id,
			NewAssigneeMembershipID:  newAssignee,
			ReassignedByMembershipID: c.MembershipID,
			Reason:                   req.Reason,
			MayAssignTo:              targets.MayAssignTo,
			OnlyVisibleTo:            visibilityOf(scope, c.MembershipID),
		})
		switch {
		// ADR 0076 W5: unknown, left and outside-the-scope targets are one answer
		case errors.Is(err, command.ErrForbiddenReassign), errors.Is(err, command.ErrInvalidAssignee):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeAssigneeNotEligible,
				"the new assignee must be a current member (not one who has left) you may give tasks to")
		default:
			writeWorkItemResult(w, log, r, a, tid, id, "reassign work item", err)
		}
	})
}

func handleDashboard(log *slog.Logger, a app.Application) http.Handler {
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
		includeTeam := strings.EqualFold(r.URL.Query().Get("include_team"), "true")
		p := permission.IdentityPermissions.Tasks.WorkItems
		if includeTeam && !authn.CanActAcrossTenants(c) &&
			!authn.Satisfies(r.Context(), p.ReadAll) && !authn.Satisfies(r.Context(), p.ReadTeam) {
			httpanswer.WriteProblem(w, http.StatusForbidden, errCodeForbidden,
				"caller lacks tasks.work_items.read_team for team view")
			return
		}
		scope, ok := scopeOr500(w, r, log, a)
		if !ok {
			return
		}
		// the counts follow the list's scope (ADR 0076 V8): without include_team the caller's own
		// work items, with it the whole scope (leavers included); both add "assigned by me" unless `mine`
		me, _ := authn.CanonicalID(c.MembershipID)
		members := []string{noMember}
		if me != "" {
			members = []string{me}
		}
		assignedBy := me
		switch {
		case strings.EqualFold(r.URL.Query().Get("mine"), "true"):
			assignedBy = "" // assigned to me only, what the list shows for `assignee=me`
		case includeTeam:
			members = scopeMembers(scope) // nil = the whole company
		}
		counts, err := a.Queries.Dashboard.Handle(r.Context(), query.DashboardQuery{
			TenantID: tid, Members: members, AssignedBy: assignedBy,
		})
		if err != nil {
			log.ErrorContext(r.Context(), "tasks: dashboard", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, DashboardResponse{
			Today:           counts.Today,
			Upcoming:        counts.Upcoming,
			Overdue:         counts.Overdue,
			CompletedToday:  counts.CompletedToday,
			TotalPending:    counts.TotalPending,
			TotalInProgress: counts.TotalInProgress,
		})
	})
}

// ----- Helpers --------------------------------------------------------------

func parseWorkItemID(w http.ResponseWriter, r *http.Request) (workitem.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("workItemId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidWorkItemID, "workItemId must be a UUID")
		return "", false
	}
	return workitem.ID(id), true
}

// writeListProblem answers a list read the port refused.
func writeListProblem(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error) {
	var bad valueError
	switch {
	case httpanswer.ListQueryProblem(w, err):
	case errors.As(err, &bad):
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidState, bad.Error())
	default:
		log.ErrorContext(r.Context(), "tasks: list work items", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
	}
}

// writeWorkItemResult answers a work-item write (ADR 0074): the work item as GET
// /tasks/work-items/{id} returns it, to a caller who holds tasks.work_items.read;
// otherwise 204 once the write committed.
func writeWorkItemResult(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenancy.ID, id workitem.ID, op string, err error) {
	httpanswer.Answer(w, r, httpanswer.Mutation[WorkItemDto]{
		Log: log, What: "tasks: read work item after " + op, Status: http.StatusOK, Err: err,
		MapErr: func(w http.ResponseWriter, err error) { mapMutationErr(w, log, r, err, op) },
		MayRead: func(ctx context.Context) bool {
			return authn.Satisfies(ctx, permission.IdentityPermissions.Tasks.WorkItems.Read)
		},
		Read: func(ctx context.Context) (WorkItemDto, error) {
			return readWorkItemDto(ctx, a, tid, id)
		},
		Hidden:    func(err error) bool { return errors.Is(err, query.ErrWorkItemNotFound) },
		WriteJSON: httpanswer.WriteJSON,
	})
}

// writeTooLong answers a free-text field the domain refused (over its limit, or holding U+0000):
// 422 with the field-named code the web switches on.
func writeTooLong(w http.ResponseWriter, err error) {
	te, _ := textlimit.Of(err)
	httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, te.Code(), te.Error())
}

// mapMutationErr maps a failed work-item write (err is never nil); success is [writeWorkItemResult].
func mapMutationErr(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error, op string) {
	if status, code, ok := reviewErrorCode(err); ok {
		httpanswer.WriteProblem(w, status, code, err.Error())
		return
	}
	switch {
	case errors.Is(err, command.ErrWorkItemNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeWorkItemNotFound, "")
	case errors.Is(err, command.ErrWorkItemTerminal):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeWorkItemTerminal, "")
	case errors.Is(err, textlimit.ErrInvalid):
		writeTooLong(w, err)
	case errors.Is(err, workitem.ErrInvalid):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeInvalidBody, err.Error())
	case errors.Is(err, workitem.ErrConflict):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeWorkItemTerminal, "")
	default:
		log.ErrorContext(r.Context(), "tasks: "+op, "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
	}
}

func workItemToDto(v query.WorkItemView) WorkItemDto {
	return WorkItemDto{
		ID:                     v.ID,
		TenantID:               v.TenantID,
		Type:                   v.Type,
		Priority:               v.Priority,
		State:                  v.State,
		Title:                  v.Title,
		Description:            v.Description,
		AssignedToMembershipID: v.AssignedToMembershipID,
		AssignedByMembershipID: v.AssignedByMembershipID,
		DueAt:                  v.DueAt,
		CompletedAt:            v.CompletedAt,
		CancelledAt:            v.CancelledAt,
		CancellationReason:     v.CancellationReason,
		BatchID:                v.BatchID,
		LeadID:                 v.LeadID,
		SourceModule:           v.SourceModule,
		SourceEntityType:       v.SourceEntityType,
		SourceEntityID:         v.SourceEntityID,
		CreatedAt:              v.CreatedAt,
		CreatedByMembershipID:  v.CreatedByMembershipID,
		Version:                v.Version,
		ReviewRequired:         v.ReviewRequired,
		ReviewerMembershipID:   v.ReviewerMembershipID,
		RemindBeforeMinutes:    v.RemindBeforeMinutes,
		SeriesID:               v.SeriesID,
	}
}
