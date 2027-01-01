package ports

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/app"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/app/query"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/taskseries"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// seriesCaller is what every series handler starts from.
type seriesCaller struct {
	tenantID tenancy.ID
	member   string
	scope    leadscope.Scope
}

func seriesCallerOr(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application) (seriesCaller, bool) {
	c, ok := authn.ClaimsFromContext(r.Context())
	effTenant, scoped := authn.EffectiveTenantID(r.Context())
	if !ok || !scoped {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
		return seriesCaller{}, false
	}
	scope, ok := scopeOr500(w, r, log, a)
	if !ok {
		return seriesCaller{}, false
	}
	member, ok := authn.CanonicalID(c.MembershipID)
	if !ok {
		member = noMember
	}
	return seriesCaller{tenantID: tenancy.ID(effTenant), member: member, scope: scope}, true
}

// sees is the one-series rule: the caller's scope reaches the assignee, or the caller made it.
func (c seriesCaller) sees(s query.SeriesView) bool {
	return c.scope.Allows(s.Definition.AssigneeID) || s.CreatedBy == c.member
}

// reaches reports whether the caller may give a series to the member: themselves, or anyone in reach.
func (c seriesCaller) reaches(member string) bool {
	may := mayAssignTo(c.scope)
	return member == c.member || may == nil || may(member)
}

// readSeries is the read behind GET and every series write: out of scope is not found.
func readSeries(ctx context.Context, a app.Application, c seriesCaller, id taskseries.ID) (TaskSeriesDto, error) {
	s, err := a.Queries.GetSeries.Handle(ctx, query.GetSeriesQuery{TenantID: c.tenantID, SeriesID: id})
	if err != nil {
		return TaskSeriesDto{}, err
	}
	if !c.sees(s) {
		return TaskSeriesDto{}, taskseries.ErrNotFound
	}
	return seriesToDto(s), nil
}

func seriesProblem(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error, op string) {
	if status, code, ok := reviewErrorCode(err); ok {
		httpanswer.WriteProblem(w, status, code, err.Error())
		return
	}
	for _, m := range []struct {
		err    error
		status int
		code   string
	}{
		{taskseries.ErrNotFound, http.StatusNotFound, errCodeSeriesNotFound},
		{taskseries.ErrInvalidType, http.StatusUnprocessableEntity, errCodeInvalidType},
		{taskseries.ErrNoWeekdays, http.StatusUnprocessableEntity, errCodeNoWeekdays},
		{taskseries.ErrInvalidMonthDay, http.StatusUnprocessableEntity, errCodeInvalidMonthDay},
		{taskseries.ErrEndBeforeStart, http.StatusUnprocessableEntity, errCodeEndBeforeStart},
		{taskseries.ErrInvalidRecurrence, http.StatusUnprocessableEntity, errCodeInvalidRecurrence},
		{taskseries.ErrInvalid, http.StatusUnprocessableEntity, errCodeInvalidBody},
		{command.ErrInvalidAssignee, http.StatusUnprocessableEntity, errCodeAssigneeInactive},
		{command.ErrNotSeriesManager, http.StatusForbidden, errCodeForbidden},
		{command.ErrSeriesChanged, http.StatusConflict, errCodeSeriesChanged},
	} {
		if errors.Is(err, m.err) {
			detail := err.Error()
			if m.status == http.StatusNotFound {
				detail = ""
			}
			httpanswer.WriteProblem(w, m.status, m.code, detail)
			return
		}
	}
	log.ErrorContext(r.Context(), "tasks: "+op, "err", err)
	httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
}

func seriesWriter(ctx context.Context, c seriesCaller) command.SeriesWriter {
	w := command.SeriesWriter{Actor: c.member}
	if authn.Satisfies(ctx, permission.IdentityPermissions.Tasks.WorkItems.Reassign) {
		w.MayReassign = c.scope.Allows
	}
	return w
}

// writeSeriesResult answers a series write as writeWorkItemResult does (ADR 0074).
func writeSeriesResult(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, c seriesCaller, id taskseries.ID, op string, err error) {
	httpanswer.Answer(w, r, httpanswer.Mutation[TaskSeriesDto]{
		Log: log, What: "tasks: read series after " + op, Status: http.StatusOK, Err: err,
		MapErr: func(w http.ResponseWriter, err error) { seriesProblem(w, log, r, err, op) },
		MayRead: func(ctx context.Context) bool {
			return authn.Satisfies(ctx, permission.IdentityPermissions.Tasks.WorkItems.Read)
		},
		Read: func(ctx context.Context) (TaskSeriesDto, error) {
			return readSeries(ctx, a, c, id)
		},
		Hidden:    func(err error) bool { return errors.Is(err, taskseries.ErrNotFound) },
		WriteJSON: httpanswer.WriteJSON,
	})
}

// optionalMembershipID is the canonical form of a sent id, empty for none; false means the problem is written.
func optionalMembershipID(w http.ResponseWriter, name string, raw *string) (string, bool) {
	if raw == nil {
		return "", true
	}
	id, ok := authn.CanonicalID(*raw)
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidMembershipID, name+" must be a UUID")
	}
	return id, ok
}

// optionalDay is a sent calendar day, zero for none; false means the problem is written.
func optionalDay(w http.ResponseWriter, name string, raw *string) (time.Time, bool) {
	if raw == nil || *raw == "" {
		return time.Time{}, true
	}
	t, err := time.Parse(time.DateOnly, *raw)
	if err != nil {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, name+" must be YYYY-MM-DD")
		return time.Time{}, false
	}
	return t, true
}

// seriesEdit turns a create or change body into the edit of a definition; only the fields sent change. A nil
// edit means the problem is already written.
func seriesEdit(w http.ResponseWriter, r *http.Request) (func(taskseries.Definition) taskseries.Definition, string) {
	bad := func(status int, code, detail string) {
		httpanswer.WriteProblem(w, status, code, detail)
	}
	var req TaskSeriesRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		bad(http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
		return nil, ""
	}
	var taskType workitem.Type
	if req.Type != nil {
		parsed, err := workitem.ParseType(*req.Type)
		if err != nil {
			bad(http.StatusUnprocessableEntity, errCodeInvalidType, err.Error())
			return nil, ""
		}
		taskType = parsed
	}
	var priority workitem.Priority
	if req.Priority != nil {
		parsed, err := workitem.ParsePriority(*req.Priority)
		if err != nil {
			bad(http.StatusBadRequest, errCodeInvalidPriority, err.Error())
			return nil, ""
		}
		priority = parsed
	}
	assignee, ok := optionalMembershipID(w, "assigned_to_membership_id", req.AssignedToMembershipID)
	if !ok {
		return nil, ""
	}
	var reviewer string
	// an empty reviewer clears it
	if req.ReviewerMembershipID != nil && *req.ReviewerMembershipID != "" {
		if reviewer, ok = optionalMembershipID(w, "reviewer_membership_id", req.ReviewerMembershipID); !ok {
			return nil, ""
		}
	}
	startsOn, ok := optionalDay(w, "starts_on", req.StartsOn)
	if !ok {
		return nil, ""
	}
	endsOn, ok := optionalDay(w, "ends_on", req.EndsOn)
	if !ok {
		return nil, ""
	}
	return func(d taskseries.Definition) taskseries.Definition {
		set(&d.Title, req.Title)
		set(&d.Description, req.Description)
		set(&d.ReviewRequired, req.ReviewRequired)
		set(&d.DueMinute, req.DueMinute)
		if req.Type != nil {
			d.Type = taskType
		}
		if req.Priority != nil {
			d.Priority = priority
		}
		if req.AssignedToMembershipID != nil {
			d.AssigneeID = assignee
		}
		if req.ReviewerMembershipID != nil {
			d.ReviewerID = reviewer
		}
		if req.Recurrence != nil {
			d.Recurrence = req.Recurrence.domain()
		}
		if req.StartsOn != nil {
			d.StartsOn = startsOn
		}
		if req.EndsOn != nil {
			d.EndsOn = endsOn
		}
		return d
	}, assignee
}

func set[T any](to, from *T) { // arch-test:bare-any-generic — strings, a bool and an int share no constraint.
	if from != nil {
		*to = *from
	}
}

const errAssigneeOutOfReach = "assignee is outside your reach"

func handleCreateSeries(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := seriesCallerOr(w, r, log, a)
		if !ok {
			return
		}
		edit, assignee := seriesEdit(w, r)
		if edit == nil {
			return
		}
		if assignee == "" {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidMembershipID, "assigned_to_membership_id must be a UUID")
			return
		}
		if !c.reaches(assignee) {
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeAssigneeNotEligible, errAssigneeOutOfReach)
			return
		}
		id, err := a.Commands.CreateSeries.Handle(r.Context(), command.CreateSeriesCommand{
			TenantID: c.tenantID, Actor: c.member,
			Definition: edit(taskseries.Definition{Priority: workitem.PriorityMedium}),
		})
		if err != nil {
			seriesProblem(w, log, r, err, "create series")
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, CreateTaskSeriesResponse{SeriesID: id.String()})
	})
}

func handleListSeries(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := seriesCallerOr(w, r, log, a)
		if !ok {
			return
		}
		params := r.URL.Query()
		opt, err := seriesSpec.ParseSortQuery(params)
		if err != nil {
			writeListProblem(w, log, r, err)
			return
		}
		cursor, err := pagination.DecodeFor(params.Get("cursor"), pagination.BindTenant(pagination.ListTasksSeries, c.tenantID), opt.Sort.String(), opt.Kind)
		if err != nil {
			writeListProblem(w, log, r, err)
			return
		}
		pageSize, ok := httpanswer.PageSize(w, params.Get("page_size"))
		if !ok {
			return
		}
		filter, err := parseSeriesFilter(params)
		if err != nil {
			writeListProblem(w, log, r, err)
			return
		}
		filter.Order = opt.Sort.String()
		if filter.Visible = scopeMembers(c.scope); filter.Visible != nil {
			filter.CreatedBy = c.member
		}
		page, err := a.Queries.ListSeries.Handle(r.Context(), query.ListSeriesQuery{TenantID: c.tenantID, Filter: filter, Cursor: cursor, PageSize: pageSize})
		if err != nil {
			seriesProblem(w, log, r, err, "list series")
			return
		}
		out := ListTaskSeriesResponse{
			Items: make([]TaskSeriesDto, 0, len(page.Items)), HasMore: page.HasMore,
			NextCursor: page.NextCursor, Sort: opt.Sort.String(),
		}
		for _, s := range page.Items {
			out.Items = append(out.Items, seriesToDto(s))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

func parseSeriesFilter(params url.Values) (taskseries.ListFilter, error) {
	f := taskseries.ListFilter{}
	raw, err := seriesSpec.Multi(params, "assignee", func(string) bool { return true })
	if err != nil {
		return f, err
	}
	for _, v := range raw {
		id, ok := authn.CanonicalID(v)
		if !ok {
			return f, valueError("assignee must be a UUID")
		}
		if !slices.Contains(f.Assignees, id) {
			f.Assignees = append(f.Assignees, id)
		}
	}
	if s := params.Get("active"); s != "" {
		active, err := strconv.ParseBool(s)
		if err != nil {
			return f, valueError("active must be true or false")
		}
		f.Active = &active
	}
	return f, nil
}

func handleGetSeries(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, id, ok := seriesTarget(w, r, log, a)
		if !ok {
			return
		}
		dto, err := readSeries(r.Context(), a, c, id)
		if err != nil {
			seriesProblem(w, log, r, err, "get series")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, dto)
	})
}

// seriesTarget resolves the caller and the {seriesId}; an id that is no UUID names no series.
func seriesTarget(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application) (seriesCaller, taskseries.ID, bool) {
	c, ok := seriesCallerOr(w, r, log, a)
	if !ok {
		return c, "", false
	}
	id, ok := authn.CanonicalID(r.PathValue("seriesId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeSeriesNotFound, "")
		return c, "", false
	}
	return c, taskseries.ID(id), true
}

func handleChangeSeries(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, id, ok := seriesTarget(w, r, log, a)
		if !ok {
			return
		}
		if _, err := readSeries(r.Context(), a, c, id); err != nil {
			seriesProblem(w, log, r, err, "change series")
			return
		}
		edit, assignee := seriesEdit(w, r)
		if edit == nil {
			return
		}
		if assignee != "" && !c.reaches(assignee) {
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeAssigneeNotEligible, errAssigneeOutOfReach)
			return
		}
		err := a.Commands.ChangeSeries.Handle(r.Context(), command.ChangeSeriesCommand{
			TenantID: c.tenantID, SeriesID: id, Writer: seriesWriter(r.Context(), c), Edit: edit,
		})
		writeSeriesResult(w, log, r, a, c, id, "change series", err)
	})
}

// handleSetSeriesActive is POST …/pause (active false) and …/resume.
func handleSetSeriesActive(log *slog.Logger, a app.Application, active bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, id, ok := seriesTarget(w, r, log, a)
		if !ok {
			return
		}
		if _, err := readSeries(r.Context(), a, c, id); err != nil {
			seriesProblem(w, log, r, err, "set series active")
			return
		}
		err := a.Commands.SetSeriesActive.Handle(r.Context(), command.SetSeriesActiveCommand{
			TenantID: c.tenantID, SeriesID: id, Writer: seriesWriter(r.Context(), c), Active: active,
		})
		writeSeriesResult(w, log, r, a, c, id, "set series active", err)
	})
}
