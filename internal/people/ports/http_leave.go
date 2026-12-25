package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/app"
	"github.com/leadkart/leadkart-go/internal/people/app/command"
	"github.com/leadkart/leadkart-go/internal/people/app/query"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
	"github.com/leadkart/leadkart-go/internal/people/domain/leaveaccount"
	"github.com/leadkart/leadkart-go/internal/people/domain/leavetype"
	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"
)

// leaveReadable is the members the caller's leave read scope covers; nil means everyone.
func leaveReadable(ctx context.Context, a app.Application) ([]string, error) {
	p := permission.IdentityPermissions.People.Leave
	scope, err := authn.ResolveLeadScope(ctx, a.Queries.Team, leadscope.Perms{ReadAll: p.ReadAll, ReadTeam: p.ReadTeam})
	if err != nil {
		return nil, err
	}
	if scope.Unrestricted() {
		return nil, nil
	}
	return append([]string{}, scope.Members()...), nil
}

// leaveDecides answers which of the members the caller may decide for.
func leaveDecides(ctx context.Context, a app.Application, tid tenancy.ID, members []string) ([]string, error) {
	p := permission.IdentityPermissions.People.Leave
	out := []string{}
	reach, err := authn.ResolveReach(ctx, a.Queries.Team, authn.ReachPerms{Company: p.ApproveAll, Team: p.Approve})
	if err != nil || !reach.Any() {
		return out, err
	}
	ranks, err := a.Queries.Staff.Ranks(ctx, tid, members)
	if err != nil {
		return nil, err
	}
	for _, m := range members {
		if rank, ok := ranks[m]; ok && reach.Covers(m, rank) {
			out = append(out, m)
		}
	}
	return out, nil
}

// leaveReaches reports whether the caller may see the member's leave: their own, their read scope,
// or one they decide for.
func leaveReaches(ctx context.Context, a app.Application, tid tenancy.ID, member string) (bool, error) {
	if own, ok := authn.CanonicalID(authn.ActorMembershipID(ctx)); ok && own == member {
		return true, nil
	}
	allowed, err := leaveReadable(ctx, a)
	if err != nil || allowed == nil || slices.Contains(allowed, member) {
		return err == nil, err
	}
	reached, err := leaveDecides(ctx, a, tid, []string{member})
	return len(reached) > 0, err
}

// seesMember answers 404 (or 500) when the caller may not see the member's leave.
func seesMember(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, tid tenancy.ID, member string, hidden error) bool {
	ok, err := leaveReaches(r.Context(), a, tid, member)
	if err == nil && !ok {
		err = hidden
	}
	if err != nil {
		answerError(w, r, log, "leave reach", err)
		return false
	}
	return true
}

// queryMember is ?member=, or the caller.
func queryMember(w http.ResponseWriter, r *http.Request) (string, bool) {
	raw := r.URL.Query().Get("member")
	if raw == "" {
		return callerMember(w, r)
	}
	member, ok := authn.CanonicalID(raw)
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "member must be a UUID")
	}
	return member, ok
}

// leaveYear is ?year=, or the leave year of today.
func leaveYear(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, tid tenancy.ID) (int, bool) {
	if raw := r.URL.Query().Get("year"); raw != "" {
		y, err := strconv.Atoi(raw)
		if err != nil || y < 2000 || y > 2100 {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "year must be between 2000 and 2100")
			return 0, false
		}
		return y, true
	}
	v, err := a.Queries.GetWorkdayPolicy.Handle(r.Context(), tid)
	if err != nil {
		answerError(w, r, log, "leave year", err)
		return 0, false
	}
	return workdaypolicy.Settings{LeaveYearStartMonth: time.Month(v.LeaveYearStartMonth)}.LeaveYear(a.Queries.DayRegister.Today()), true
}

// leaveSpan reads the dates and halves; an absent half means the whole day.
func leaveSpan(from, to, fromHalf, toHalf string) (leaveaccount.Span, string) {
	s := leaveaccount.Span{FromHalf: leaveaccount.Half(fromHalf), ToHalf: leaveaccount.Half(toHalf)}
	var err error
	if s.From, err = time.Parse(time.DateOnly, from); err != nil {
		return s, "from_date"
	}
	if s.To, err = time.Parse(time.DateOnly, to); err != nil {
		return s, "to_date"
	}
	if fromHalf == "" {
		s.FromHalf = leaveaccount.Full
	}
	if toHalf == "" {
		s.ToHalf = leaveaccount.Full
	}
	return s, ""
}

func handlePreviewLeave(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		q := r.URL.Query()
		member, ok := queryMember(w, r)
		if !ok || !seesMember(w, r, log, a, tid, member, leaveaccount.ErrRequestNotFound) {
			return
		}
		typeID, ok := authn.CanonicalID(q.Get("leave_type_id"))
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "leave_type_id must be a UUID")
			return
		}
		span, bad := leaveSpan(q.Get("from_date"), q.Get("to_date"), q.Get("from_half"), q.Get("to_half"))
		// bounded so a preview cannot walk centuries of days
		if bad == "" && span.To.Sub(span.From) > 366*24*time.Hour {
			bad = "to_date"
		}
		if bad != "" {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, bad+" is not a usable date")
			return
		}
		v, err := a.Queries.LeavePreview.Handle(r.Context(), query.LeavePreviewQuery{
			TenantID: tid, Member: member, TypeID: leavetype.ID(typeID), Span: span,
		})
		if err != nil {
			answerError(w, r, log, "preview leave", err)
			return
		}
		out := LeavePreviewDto{
			HalfDays: v.HalfDays, Unlimited: v.Unlimited, AvailableAfterHalfDays: v.AvailableAfterHalfDays,
			HolidaysInRange: make([]LeaveHolidayDto, 0, len(v.Holidays)),
		}
		for _, h := range v.Holidays {
			out.HolidaysInRange = append(out.HolidaysInRange, LeaveHolidayDto{Date: h.Date.Format(time.DateOnly), Name: h.Name})
		}
		if v.Refusal != nil {
			p, ok := leaveProblem(v.Refusal)
			if !ok {
				answerError(w, r, log, "preview leave", v.Refusal)
				return
			}
			out.RefusalCode = p.code
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

func handleApplyLeave(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		member, ok := callerMember(w, r)
		var req ApplyLeaveRequest
		if !ok || !decodeStrict(w, r, &req) {
			return
		}
		typeID, ok := authn.CanonicalID(req.LeaveTypeID)
		if !ok {
			writeFieldError(w, "leave_type_id", "invalid")
			return
		}
		span, bad := leaveSpan(req.FromDate, req.ToDate, req.FromHalf, req.ToHalf)
		if bad == "" && span.To.Sub(span.From) > 366*24*time.Hour {
			bad = "to_date"
		}
		if bad != "" {
			writeFieldError(w, bad, "invalid")
			return
		}
		id, err := a.Commands.ApplyLeave.Handle(r.Context(), command.ApplyLeaveCommand{
			TenantID: tid, Member: member, TypeID: leavetype.ID(typeID), Span: span, Reason: req.Reason,
		})
		if err != nil {
			answerError(w, r, log, "apply leave", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, CreatedLeaveRequestResponse{ID: string(id)})
	})
}

func leaveRequestDto(row query.LeaveRow, names map[string]string) LeaveRequestDto {
	s := row.Request
	return LeaveRequestDto{
		ID: string(s.ID), MembershipID: row.Member, MemberName: names[row.Member], LeaveTypeID: string(s.TypeID),
		FromDate: s.From.Format(time.DateOnly), ToDate: s.To.Format(time.DateOnly),
		FromHalf: string(s.FromHalf), ToHalf: string(s.ToHalf), HalfDays: s.HalfDays, Reason: s.Reason,
		State: string(s.State), AppliedAt: s.AppliedAt, ManagerMembershipID: s.ManagerAtApply,
		DecidedBy: s.DecidedBy, DecidedAt: timeOrNil(s.DecidedAt), DecisionReason: s.DecisionReason,
		CancelledBy: s.CancelledBy, CancelledAt: timeOrNil(s.CancelledAt), CancelReason: s.CancelReason,
	}
}

func leaveBalanceDto(b leaveaccount.Balance) LeaveBalanceDto {
	return LeaveBalanceDto{
		LeaveTypeID: string(b.TypeID), GrantedHalfDays: b.GrantedHalfDays, CarriedHalfDays: b.CarriedHalfDays, CarriedOutHalfDays: b.CarriedOutHalfDays,
		AdjustedHalfDays: b.AdjustedHalfDays, TakenHalfDays: b.TakenHalfDays, PendingHalfDays: b.PendingHalfDays,
		AvailableHalfDays: b.AvailableHalfDays,
	}
}

func leaveBalanceDtos(rows []leaveaccount.Balance) []LeaveBalanceDto {
	out := make([]LeaveBalanceDto, 0, len(rows))
	for _, b := range rows {
		out = append(out, leaveBalanceDto(b))
	}
	return out
}

func leaveRequestID(w http.ResponseWriter, r *http.Request) (leaveaccount.RequestID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("requestId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidID, "requestId path parameter must be a UUID")
	}
	return leaveaccount.RequestID(id), ok
}

// visibleLeaveRequest reads the path's request, 404 when the caller may not see it.
func visibleLeaveRequest(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, tid tenancy.ID) (query.LeaveRow, bool) {
	id, ok := leaveRequestID(w, r)
	if !ok {
		return query.LeaveRow{}, false
	}
	row, err := a.Queries.GetLeaveRequest.Handle(r.Context(), query.GetLeaveRequestQuery{TenantID: tid, ID: id})
	if err != nil {
		answerError(w, r, log, "get leave request", err)
		return row, false
	}
	return row, seesMember(w, r, log, a, tid, row.Member, leaveaccount.ErrRequestNotFound)
}

func leaveDetail(ctx context.Context, a app.Application, tid tenancy.ID, row query.LeaveRow) (LeaveRequestDetailDto, error) {
	var out LeaveRequestDetailDto
	names, everyone, err := memberNames(ctx, a, tid)
	if err != nil {
		return out, err
	}
	out = LeaveRequestDetailDto{LeaveRequestDto: leaveRequestDto(row, names), Overlapping: []LeaveRequestDto{}}
	v, err := a.Queries.GetWorkdayPolicy.Handle(ctx, tid)
	if err != nil {
		return out, err
	}
	year := workdaypolicy.Settings{LeaveYearStartMonth: time.Month(v.LeaveYearStartMonth)}.LeaveYear(row.Request.From)
	balances, err := a.Queries.LeaveBalances.Handle(ctx, query.LeaveBalancesQuery{TenantID: tid, Members: []string{row.Member}, Year: year})
	if err != nil {
		return out, err
	}
	out.Balance = LeaveBalanceDto{LeaveTypeID: string(row.Request.TypeID)}
	for _, b := range balances.Balances[row.Member] {
		if b.TypeID == row.Request.TypeID {
			out.Balance = leaveBalanceDto(b)
		}
	}
	allowed, err := leaveReadable(ctx, a)
	if err != nil {
		return out, err
	}
	if allowed != nil {
		decides, err := leaveDecides(ctx, a, tid, everyone)
		if err != nil {
			return out, err
		}
		allowed = append(allowed, decides...)
	}
	others, err := a.Queries.OverlappingLeave.Handle(ctx, query.OverlapFilter{
		TenantID: tid, From: row.Request.From, To: row.Request.To, Members: allowed,
		States: []leaveaccount.State{leaveaccount.Pending, leaveaccount.Approved},
	})
	if err != nil {
		return out, err
	}
	for _, o := range others {
		if o.Member != row.Member {
			out.Overlapping = append(out.Overlapping, leaveRequestDto(o, names))
		}
	}
	return out, nil
}

func handleGetLeaveRequest(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		row, ok := visibleLeaveRequest(w, r, log, a, tid)
		if !ok {
			return
		}
		dto, err := leaveDetail(r.Context(), a, tid, row)
		if err != nil {
			answerError(w, r, log, "get leave request", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, dto)
	})
}

func answerLeave(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, tid tenancy.ID, id leaveaccount.RequestID, what string, err error) {
	httpanswer.Answer(w, r, httpanswer.Mutation[LeaveRequestDetailDto]{
		Log: log, What: "read leave request after write", Status: http.StatusOK, Err: err,
		MapErr: func(w http.ResponseWriter, err error) { answerError(w, r, log, what, err) },
		Read: func(ctx context.Context) (LeaveRequestDetailDto, error) {
			row, err := a.Queries.GetLeaveRequest.Handle(ctx, query.GetLeaveRequestQuery{TenantID: tid, ID: id})
			if err != nil {
				return LeaveRequestDetailDto{}, err
			}
			return leaveDetail(ctx, a, tid, row)
		},
		WriteJSON: httpanswer.WriteJSON,
	})
}

// handleLeaveDecision runs an approval or rejection of another member's request and answers it.
func handleLeaveDecision(log *slog.Logger, a app.Application, what string,
	write func(context.Context, command.DecideLeaveCommand) error, withReason bool,
) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		actor, ok := callerMember(w, r)
		if !ok {
			return
		}
		id, ok := leaveRequestID(w, r)
		var req LeaveDecisionRequest
		if !ok || withReason && !decodeStrict(w, r, &req) {
			return
		}
		row, err := a.Queries.GetLeaveRequest.Handle(r.Context(), query.GetLeaveRequestQuery{TenantID: tid, ID: id})
		if err != nil {
			answerError(w, r, log, what, err)
			return
		}
		if row.Member == actor {
			answerError(w, r, log, what, leaveaccount.ErrSelfDecision)
			return
		}
		reached, err := leaveDecides(r.Context(), a, tid, []string{row.Member})
		if err == nil && len(reached) == 0 {
			err = leaveaccount.ErrRequestNotFound
		}
		if err != nil {
			answerError(w, r, log, what, err)
			return
		}
		err = write(r.Context(), command.DecideLeaveCommand{TenantID: tid, ID: id, By: actor, Reason: req.Reason})
		answerLeave(w, r, log, a, tid, id, what, err)
	})
}

func handleApproveLeave(log *slog.Logger, a app.Application) http.Handler {
	return handleLeaveDecision(log, a, "approve leave", func(ctx context.Context, c command.DecideLeaveCommand) error {
		return a.Commands.ApproveLeave.Handle(ctx, c)
	}, false)
}

func handleRejectLeave(log *slog.Logger, a app.Application) http.Handler {
	return handleLeaveDecision(log, a, "reject leave", func(ctx context.Context, c command.DecideLeaveCommand) error {
		return a.Commands.RejectLeave.Handle(ctx, c)
	}, true)
}

func handleCancelLeave(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		actor, ok := callerMember(w, r)
		if !ok {
			return
		}
		id, ok := leaveRequestID(w, r)
		var req LeaveDecisionRequest
		if !ok || !decodeStrict(w, r, &req) {
			return
		}
		row, err := a.Queries.GetLeaveRequest.Handle(r.Context(), query.GetLeaveRequestQuery{TenantID: tid, ID: id})
		if err != nil {
			answerError(w, r, log, "cancel leave", err)
			return
		}
		approver := false
		if row.Member != actor {
			reached, err := leaveDecides(r.Context(), a, tid, []string{row.Member})
			if err == nil && len(reached) == 0 {
				err = leaveaccount.ErrRequestNotFound
			}
			if err != nil {
				answerError(w, r, log, "cancel leave", err)
				return
			}
			approver = true
		}
		err = a.Commands.CancelLeave.Handle(r.Context(), command.DecideLeaveCommand{
			TenantID: tid, ID: id, By: actor, Reason: req.Reason, Approver: approver,
		})
		answerLeave(w, r, log, a, tid, id, "cancel leave", err)
	})
}

// leaveBox narrows the list to the caller's own, their read scope or what waits for them.
func leaveBox(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, in *query.ListLeaveRequestsQuery, box string, everyone []string) bool {
	var err error
	switch box {
	case "", "mine":
		own, ok := callerMember(w, r)
		if !ok {
			return false
		}
		in.Members = []string{own}
	case "all":
		in.Members, err = leaveReadable(r.Context(), a)
	case "to_decide":
		in.State = leaveaccount.Pending
		in.Members, err = leaveDecides(r.Context(), a, in.TenantID, everyone)
		own, _ := authn.CanonicalID(authn.ActorMembershipID(r.Context()))
		in.Members = slices.DeleteFunc(in.Members, func(m string) bool { return m == own })
	default:
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "box must be mine, all or to_decide")
		return false
	}
	if err != nil {
		answerError(w, r, log, "list leave requests", err)
		return false
	}
	return true
}

// narrowStaff names every member and picks those the department and name filters keep.
func narrowStaff(members []attendance.Member, department, search string) (names map[string]string, everyone, matching []string) {
	names, everyone, matching = map[string]string{}, []string{}, []string{}
	for _, m := range members {
		names[m.ID], everyone = m.Name, append(everyone, m.ID)
		if (department == "" || m.Department == department) && strings.Contains(strings.ToLower(m.Name), search) {
			matching = append(matching, m.ID)
		}
	}
	return names, everyone, matching
}

func handleListLeaveRequests(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		q := r.URL.Query()
		dates, err := leaveRequestsSpec.ParseDateRange(q, "from")
		if httpanswer.ListQueryProblem(w, err) {
			return
		}
		opt, err := leaveRequestsSpec.ParseSortQuery(q)
		if httpanswer.ListQueryProblem(w, err) {
			return
		}
		cursor, err := pagination.DecodeFor(q.Get("cursor"), pagination.BindTenant(pagination.ListPeopleLeaveRequests, tid), opt.Sort.String(), opt.Kind)
		if httpanswer.ListQueryProblem(w, err) {
			return
		}
		search, err := leaveRequestsSpec.PrefixQuery(q, "q", 1, 100)
		if httpanswer.ListQueryProblem(w, err) {
			return
		}
		size, ok := httpanswer.PageSize(w, q.Get("page_size"))
		if !ok {
			return
		}
		in := query.ListLeaveRequestsQuery{
			TenantID: tid, State: leaveaccount.State(q.Get("state")), ByApplied: opt.Sort.Key == "applied",
			Ascending: strings.HasSuffix(opt.Sort.String(), ":asc"), Cursor: cursor, PageSize: size,
		}
		if in.State != "" && !slices.Contains(leaveRequestsSpec.URLValues["state"].Values(), string(in.State)) {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "state is not a leave state")
			return
		}
		if dates.From != nil {
			in.From = *dates.From
		}
		if dates.To != nil {
			in.To = *dates.To
		}
		ids := map[string]string{"type": q.Get("type"), "member": q.Get("member")}
		for name, raw := range ids {
			if raw == "" {
				continue
			}
			if ids[name], ok = authn.CanonicalID(raw); !ok {
				httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, name+" must be a UUID")
				return
			}
		}
		in.TypeID = leavetype.ID(ids["type"])
		members, err := a.Queries.Staff.Members(r.Context(), tid)
		if err != nil {
			answerError(w, r, log, "list leave requests", err)
			return
		}
		names, everyone, matching := narrowStaff(members, q.Get("department"), strings.ToLower(strings.TrimSpace(search)))
		if !leaveBox(w, r, log, a, &in, q.Get("box"), everyone) {
			return
		}
		if ids["member"] != "" {
			in.Members = only(in.Members, []string{ids["member"]})
		}
		if q.Get("department") != "" || strings.TrimSpace(search) != "" {
			in.Members = only(in.Members, matching)
		}
		page, err := a.Queries.LeaveRequests.Handle(r.Context(), in)
		if err != nil {
			answerError(w, r, log, "list leave requests", err)
			return
		}
		items := make([]LeaveRequestDto, 0, len(page.Items))
		for _, row := range page.Items {
			items = append(items, leaveRequestDto(row, names))
		}
		httpanswer.WriteJSON(w, http.StatusOK, ListLeaveRequestsResponse{Items: items, HasMore: page.HasMore, NextCursor: page.NextCursor})
	})
}

func memberBalances(ctx context.Context, a app.Application, tid tenancy.ID, member string, year int) (LeaveBalancesResponse, error) {
	v, err := a.Queries.LeaveBalances.Handle(ctx, query.LeaveBalancesQuery{TenantID: tid, Members: []string{member}, Year: year})
	if err != nil {
		return LeaveBalancesResponse{}, err
	}
	return LeaveBalancesResponse{
		Year: year, MembershipID: member, Types: leaveTypeDtos(v.Types), Balances: leaveBalanceDtos(v.Balances[member]),
	}, nil
}

func handleLeaveBalances(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		member, ok := queryMember(w, r)
		if !ok || !seesMember(w, r, log, a, tid, member, errMemberNotFound) {
			return
		}
		year, ok := leaveYear(w, r, log, a, tid)
		if !ok {
			return
		}
		dto, err := memberBalances(r.Context(), a, tid, member, year)
		if err != nil {
			answerError(w, r, log, "leave balances", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, dto)
	})
}

var (
	errMemberNotFound = errors.New("leave: member not found")
	errRankNotCovered = errors.New("leave: member is not below the caller")
)

// adjustable refuses a balance the caller may not move: their own, an unknown member's, or one of
// a rank they do not cover.
func adjustable(ctx context.Context, a app.Application, tid tenancy.ID, actor, member string) error {
	if actor == member {
		return leaveaccount.ErrSelfDecision
	}
	ranks, err := a.Queries.Staff.Ranks(ctx, tid, []string{member})
	if err != nil {
		return err
	}
	rank, known := ranks[member]
	if !known {
		return errMemberNotFound
	}
	reach, err := authn.ResolveReach(ctx, a.Queries.Team, authn.ReachPerms{Company: permission.IdentityPermissions.People.Configure})
	if err == nil && !reach.Covers(member, rank) {
		err = errRankNotCovered
	}
	return err
}

func handleAdjustLeave(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		actor, ok := callerMember(w, r)
		var req LeaveAdjustmentRequest
		if !ok || !decodeStrict(w, r, &req) {
			return
		}
		member, ok := authn.CanonicalID(req.MembershipID)
		if !ok {
			writeFieldError(w, "membership_id", "invalid")
			return
		}
		typeID, ok := authn.CanonicalID(req.LeaveTypeID)
		if !ok {
			writeFieldError(w, "leave_type_id", "invalid")
			return
		}
		if req.Year < 2000 || req.Year > 2100 {
			writeFieldError(w, "year", "out_of_range")
			return
		}
		err := adjustable(r.Context(), a, tid, actor, member)
		if err == nil {
			err = a.Commands.AdjustLeave.Handle(r.Context(), command.AdjustLeaveCommand{
				TenantID: tid, Member: member, TypeID: leavetype.ID(typeID), Year: req.Year,
				HalfDays: req.HalfDays, Reason: req.Reason, By: actor,
			})
		}
		// The write stands, so a caller who may not read the balances gets no body.
		if err == nil {
			if reached, rerr := leaveReaches(r.Context(), a, tid, member); rerr != nil || !reached {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		httpanswer.Answer(w, r, httpanswer.Mutation[LeaveBalancesResponse]{
			Log: log, What: "read leave balances after write", Status: http.StatusOK, Err: err,
			MapErr: func(w http.ResponseWriter, err error) { answerError(w, r, log, "adjust leave", err) },
			Read: func(ctx context.Context) (LeaveBalancesResponse, error) {
				return memberBalances(ctx, a, tid, member, req.Year)
			},
			WriteJSON: httpanswer.WriteJSON,
		})
	})
}

func handleBalanceRegister(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		q := r.URL.Query()
		opt, err := leaveBalancesSpec.ParseSortQuery(q)
		if httpanswer.ListQueryProblem(w, err) {
			return
		}
		cursor, err := pagination.DecodeFor(q.Get("cursor"), pagination.BindTenant(pagination.ListPeopleLeaveBalances, tid), opt.Sort.String(), opt.Kind)
		if httpanswer.ListQueryProblem(w, err) {
			return
		}
		search, err := leaveBalancesSpec.PrefixQuery(q, "q", 1, 100)
		if httpanswer.ListQueryProblem(w, err) {
			return
		}
		size, ok := httpanswer.PageSize(w, q.Get("page_size"))
		if !ok {
			return
		}
		typeID := q.Get("type")
		if typeID != "" {
			if typeID, ok = authn.CanonicalID(typeID); !ok {
				httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "type must be a UUID")
				return
			}
		}
		year, ok := leaveYear(w, r, log, a, tid)
		if !ok {
			return
		}
		allowed, err := leaveReadable(r.Context(), a)
		if err != nil {
			answerError(w, r, log, "balance register", err)
			return
		}
		reg, err := a.Queries.BalanceRegister.Handle(r.Context(), query.BalanceRegisterQuery{
			TenantID: tid, Year: year, TypeID: leavetype.ID(typeID),
			Filter: query.RegisterFilter{Members: allowed, Department: q.Get("department"), Search: strings.TrimSpace(search)},
			Sort:   query.RegisterSort{Key: opt.Sort.String(), Cursor: cursor, PageSize: size},
		})
		if err != nil {
			answerError(w, r, log, "balance register", err)
			return
		}
		out := LeaveBalanceRegisterResponse{
			Year: year, Types: leaveTypeDtos(reg.Types), Items: make([]LeaveBalanceRegisterRowDto, 0, len(reg.Page.Items)),
			HasMore: reg.Page.HasMore, NextCursor: reg.Page.NextCursor,
		}
		for _, row := range reg.Page.Items {
			m := row.Member
			out.Items = append(out.Items, LeaveBalanceRegisterRowDto{
				Member:   RegisterMemberDto{ID: m.ID, Name: m.Name, Designation: m.Designation, Department: m.Department},
				Balances: leaveBalanceDtos(row.Balances),
			})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

type problem struct {
	status       int
	code, detail string
}

// leaveProblem is the wire form of a leave refusal; ok is false for anything else.
func leaveProblem(err error) (problem, bool) {
	for _, m := range []struct {
		err error
		p   problem
	}{
		{leaveaccount.ErrRequestNotFound, problem{http.StatusNotFound, ErrCodeLeaveRequestNotFound, "leave request not found"}},
		{errMemberNotFound, problem{http.StatusNotFound, ErrCodeLeaveRequestNotFound, "member not found"}},
		{leavetype.ErrNotFound, problem{http.StatusNotFound, ErrCodeLeaveTypeNotFound, "leave type not found"}},
		{leavetype.ErrCodeTaken, problem{http.StatusConflict, ErrCodeLeaveTypeCodeTaken, "an active type already uses this code"}},
		{leavetype.ErrNameTaken, problem{http.StatusConflict, ErrCodeLeaveTypeNameTaken, "an active type already uses this name"}},
		{leaveaccount.ErrTypeInactive, problem{http.StatusConflict, ErrCodeLeaveTypeInactive, "this leave type is no longer offered"}},
		{leaveaccount.ErrOverlaps, problem{http.StatusConflict, ErrCodeLeaveOverlaps, "leave is already asked for on these dates"}},
		{leaveaccount.ErrInsufficientBalance, problem{http.StatusConflict, ErrCodeInsufficientBalance, "not enough balance"}},
		{leaveaccount.ErrNotPending, problem{http.StatusConflict, ErrCodeRequestNotPending, "the request is already decided"}},
		{leaveaccount.ErrLeaveStarted, problem{http.StatusConflict, ErrCodeLeaveStarted, "the leave has already started"}},
		{errRankNotCovered, problem{http.StatusForbidden, "forbidden", "member is not below the caller"}},
		{leaveaccount.ErrSelfDecision, problem{http.StatusForbidden, ErrCodeSelfDecision, "nobody decides their own request"}},
		{leaveaccount.ErrHalfDayNotAllowed, problem{http.StatusUnprocessableEntity, ErrCodeHalfDayNotAllowed, "this leave type allows no half days"}},
		{leaveaccount.ErrCrossesLeaveYear, problem{http.StatusUnprocessableEntity, ErrCodeCrossesLeaveYear, "apply for each leave year separately"}},
		{leaveaccount.ErrNoWorkingDays, problem{http.StatusUnprocessableEntity, ErrCodeNoWorkingDays, "there is no working day in these dates"}},
	} {
		if errors.Is(err, m.err) {
			return m.p, true
		}
	}
	return problem{}, false
}

// answerLeaveError writes a leave refusal and reports whether err was one.
func answerLeaveError(w http.ResponseWriter, err error) bool {
	for _, f := range []struct {
		err   error
		field string
	}{
		{leaveaccount.ErrHalf, "from_half"}, {leaveaccount.ErrDates, "to_date"}, {leaveaccount.ErrReason, "reason"},
		{leaveaccount.ErrHalfDays, "half_days"}, {leavetype.ErrCode, "code"}, {leavetype.ErrName, "name"},
		{leavetype.ErrQuota, "yearly_quota_half_days"}, {leavetype.ErrCarryForward, "carry_forward_max_half_days"},
	} {
		if errors.Is(err, f.err) {
			writeFieldError(w, f.field, "invalid")
			return true
		}
	}
	p, ok := leaveProblem(err)
	if ok {
		httpanswer.WriteProblem(w, p.status, p.code, p.detail)
	}
	return ok
}
