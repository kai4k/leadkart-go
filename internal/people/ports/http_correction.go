package ports

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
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
	"github.com/leadkart/leadkart-go/internal/people/domain/correction"
	"github.com/leadkart/leadkart-go/internal/people/domain/signin"
)

// covered answers which of the members the caller may mark or decide for; an id that is no member of
// the company is never covered.
func covered(ctx context.Context, a app.Application, tid tenancy.ID, members []string) ([]string, error) {
	p := permission.IdentityPermissions.People.Attendance
	return coveredBy(ctx, a, tid, members, authn.ReachPerms{Company: p.ManageAll, Team: p.Manage})
}

// coveredBy is covered for any decision tier; never the caller.
func coveredBy(ctx context.Context, a app.Application, tid tenancy.ID, members []string, perms authn.ReachPerms) ([]string, error) {
	reach, err := authn.ResolveReach(ctx, a.Queries.Team, perms)
	out := []string{}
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

func memberNames(ctx context.Context, a app.Application, tid tenancy.ID) (map[string]string, []string, error) {
	members, err := a.Queries.Staff.Members(ctx, tid)
	if err != nil {
		return nil, nil, err
	}
	names, ids := make(map[string]string, len(members)), make([]string, 0, len(members))
	for _, m := range members {
		names[m.ID], ids = m.Name, append(ids, m.ID)
	}
	return names, ids, nil
}

func correctionDto(s query.CorrectionView, names map[string]string) CorrectionDto {
	return CorrectionDto{
		ID: string(s.ID), MembershipID: s.Member, MemberName: names[s.Member], BusinessDate: s.BusinessDate.Format(time.DateOnly),
		StartedAt: timeOrNil(s.StartAt), EndedAt: timeOrNil(s.EndAt), Reason: s.Reason, State: string(s.State),
		RequestedBy: s.RequestedBy, RequestedAt: s.RequestedAt, ManagerMembershipID: s.ManagerAtRequest,
		DecidedBy: s.DecidedBy, DecidedAt: timeOrNil(s.DecidedAt), DecisionReason: s.DecisionReason,
	}
}

func readCorrection(ctx context.Context, a app.Application, tid tenancy.ID, id correction.ID) (CorrectionDto, error) {
	s, err := a.Queries.GetCorrection.Handle(ctx, query.GetCorrectionQuery{TenantID: tid, ID: id})
	if err != nil {
		return CorrectionDto{}, err
	}
	names, _, err := memberNames(ctx, a, tid)
	if err != nil {
		return CorrectionDto{}, err
	}
	return correctionDto(s, names), nil
}

func correctionID(w http.ResponseWriter, r *http.Request) (correction.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("correctionId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidID, "correctionId path parameter must be a UUID")
	}
	return correction.ID(id), ok
}

func handleRequestCorrection(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		actor, ok := callerMember(w, r)
		var req RequestCorrectionRequest
		if !ok || !decodeStrict(w, r, &req) {
			return
		}
		member := actor
		if req.MembershipID != "" {
			if member, ok = authn.CanonicalID(req.MembershipID); !ok {
				writeFieldError(w, "membership_id", "invalid")
				return
			}
		}
		date, err := time.Parse(time.DateOnly, req.BusinessDate)
		if err != nil {
			writeFieldError(w, "business_date", "invalid")
			return
		}
		if member == actor {
			if !authn.Satisfies(r.Context(), permission.IdentityPermissions.People.Attendance.Record) {
				httpanswer.WriteProblem(w, http.StatusForbidden, "forbidden", "caller may not file for themselves")
				return
			}
		} else {
			reached, err := covered(r.Context(), a, tid, []string{member})
			if err != nil {
				answerError(w, r, log, "request correction", err)
				return
			}
			if len(reached) == 0 {
				httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeDayNotFound, "member not found")
				return
			}
		}
		in := command.RequestCorrectionCommand{TenantID: tid, Actor: actor, Member: member, Date: date, Reason: req.Reason}
		if req.StartedAt != nil {
			in.StartAt = *req.StartedAt
		}
		if req.EndedAt != nil {
			in.EndAt = *req.EndedAt
		}
		id, err := a.Commands.RequestCorrection.Handle(r.Context(), in)
		if err != nil {
			answerError(w, r, log, "request correction", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, CreatedCorrectionResponse{ID: string(id)})
	})
}

// handleDecision runs an approval or rejection of another member's correction and answers it.
func handleDecision(log *slog.Logger, a app.Application, what string,
	write func(context.Context, command.DecideCorrectionCommand) error, withReason bool,
) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		actor, ok := callerMember(w, r)
		if !ok {
			return
		}
		id, ok := correctionID(w, r)
		var req RejectCorrectionRequest
		if !ok || withReason && !decodeStrict(w, r, &req) {
			return
		}
		s, err := a.Queries.GetCorrection.Handle(r.Context(), query.GetCorrectionQuery{TenantID: tid, ID: id})
		if err != nil {
			answerError(w, r, log, what, err)
			return
		}
		if s.Member == actor {
			answerError(w, r, log, what, correction.ErrSelfDecision)
			return
		}
		reached, err := covered(r.Context(), a, tid, []string{s.Member})
		if err != nil {
			answerError(w, r, log, what, err)
			return
		}
		if len(reached) == 0 {
			answerError(w, r, log, what, correction.ErrNotFound)
			return
		}
		err = write(r.Context(), command.DecideCorrectionCommand{TenantID: tid, ID: id, By: actor, Reason: req.Reason})
		answerCorrection(w, r, log, a, tid, id, what, err)
	})
}

func answerCorrection(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, tid tenancy.ID, id correction.ID, what string, err error) {
	httpanswer.Answer(w, r, httpanswer.Mutation[CorrectionDto]{
		Log: log, What: "read correction after write", Status: http.StatusOK, Err: err,
		MapErr:    func(w http.ResponseWriter, err error) { answerError(w, r, log, what, err) },
		Read:      func(ctx context.Context) (CorrectionDto, error) { return readCorrection(ctx, a, tid, id) },
		WriteJSON: httpanswer.WriteJSON,
	})
}

func handleApproveCorrection(log *slog.Logger, a app.Application) http.Handler {
	return handleDecision(log, a, "approve correction", func(ctx context.Context, c command.DecideCorrectionCommand) error {
		return a.Commands.ApproveCorrection.Handle(ctx, c)
	}, false)
}

func handleRejectCorrection(log *slog.Logger, a app.Application) http.Handler {
	return handleDecision(log, a, "reject correction", func(ctx context.Context, c command.DecideCorrectionCommand) error {
		return a.Commands.RejectCorrection.Handle(ctx, c)
	}, true)
}

func handleCancelCorrection(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		actor, ok := callerMember(w, r)
		if !ok {
			return
		}
		id, ok := correctionID(w, r)
		if !ok {
			return
		}
		err := a.Commands.CancelCorrection.Handle(r.Context(), command.DecideCorrectionCommand{TenantID: tid, ID: id, By: actor})
		answerCorrection(w, r, log, a, tid, id, "cancel correction", err)
	})
}

func handleGetCorrection(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		id, ok := correctionID(w, r)
		if !ok {
			return
		}
		dto, err := readCorrection(r.Context(), a, tid, id)
		if err != nil {
			answerError(w, r, log, "get correction", err)
			return
		}
		if !mayReadCorrection(w, r, log, a, tid, dto.MembershipID) {
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, dto)
	})
}

// mayReadCorrection allows the member's own, a read scope, or whoever may decide it.
func mayReadCorrection(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, tid tenancy.ID, member string) bool {
	p := permission.IdentityPermissions.People.Attendance
	if own, ok := authn.CanonicalID(authn.ActorMembershipID(r.Context())); ok && own == member {
		return true
	}
	scope, err := authn.ResolveLeadScope(r.Context(), a.Queries.Team, leadscope.Perms{ReadAll: p.ReadAll, ReadTeam: p.ReadTeam})
	if err == nil && scope.Allows(member) {
		return true
	}
	var reached []string
	if err == nil {
		reached, err = covered(r.Context(), a, tid, []string{member})
	}
	if err == nil && len(reached) > 0 {
		return true
	}
	if err == nil {
		err = correction.ErrNotFound
	}
	answerError(w, r, log, "get correction", err)
	return false
}

// readable is the members the caller's attendance read scope covers; nil means everyone.
func readable(ctx context.Context, a app.Application) ([]string, error) {
	p := permission.IdentityPermissions.People.Attendance
	return scoped(ctx, a, leadscope.Perms{ReadAll: p.ReadAll, ReadTeam: p.ReadTeam})
}

// scoped is the members a read scope covers; nil means everyone.
func scoped(ctx context.Context, a app.Application, perms leadscope.Perms) ([]string, error) {
	scope, err := authn.ResolveLeadScope(ctx, a.Queries.Team, perms)
	if err != nil {
		return nil, err
	}
	if scope.Unrestricted() {
		return nil, nil
	}
	return append([]string{}, scope.Members()...), nil
}

// only narrows allowed (nil means everyone) to the wanted members.
func only(allowed, wanted []string) []string {
	out := []string{}
	for _, m := range wanted {
		if allowed == nil || slices.Contains(allowed, m) {
			out = append(out, m)
		}
	}
	return out
}

func handleListCorrections(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		q := r.URL.Query()
		dates, err := correctionsSpec.ParseDateRange(q, "date")
		if httpanswer.ListQueryProblem(w, err) {
			return
		}
		opt, err := correctionsSpec.ParseSortQuery(q)
		if httpanswer.ListQueryProblem(w, err) {
			return
		}
		cursor, err := pagination.DecodeFor(q.Get("cursor"), pagination.BindTenant(pagination.ListPeopleAttendanceCorrections, tid), opt.Sort.String(), opt.Kind)
		if httpanswer.ListQueryProblem(w, err) {
			return
		}
		size, ok := httpanswer.PageSize(w, q.Get("page_size"))
		if !ok {
			return
		}
		in := query.ListCorrectionsQuery{
			TenantID: tid, State: correction.State(q.Get("state")), ByDate: opt.Sort.Key == "date", Cursor: cursor, PageSize: size,
		}
		if in.State != "" && !slices.Contains(correctionsSpec.URLValues["state"].Values(), string(in.State)) {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "state is not a correction state")
			return
		}
		if dates.From != nil {
			in.From = *dates.From
		}
		if dates.To != nil {
			in.To = *dates.To
		}
		member := q.Get("member")
		if member != "" {
			if member, ok = authn.CanonicalID(member); !ok {
				httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "member must be a UUID")
				return
			}
		}
		names, everyone, err := memberNames(r.Context(), a, tid)
		if err != nil {
			answerError(w, r, log, "list corrections", err)
			return
		}
		if !boxMembers(w, r, log, a, &in, q.Get("box"), everyone) {
			return
		}
		if member != "" {
			in.Members = only(in.Members, []string{member})
		}
		page, err := a.Queries.ListCorrections.Handle(r.Context(), in)
		if err != nil {
			answerError(w, r, log, "list corrections", err)
			return
		}
		items := make([]CorrectionDto, 0, len(page.Items))
		for _, s := range page.Items {
			items = append(items, correctionDto(s, names))
		}
		httpanswer.WriteJSON(w, http.StatusOK, ListCorrectionsResponse{Items: items, HasMore: page.HasMore, NextCursor: page.NextCursor})
	})
}

func signInDtos(rows []query.SignInView) []SignInDto {
	out := make([]SignInDto, 0, len(rows))
	for _, s := range rows {
		out = append(out, SignInDto{SignedInAt: s.At})
	}
	return out
}

func handleListSignIns(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		q := r.URL.Query()
		member := q.Get("member")
		var ok bool
		if member == "" {
			if member, ok = callerMember(w, r); !ok {
				return
			}
		} else if member, ok = authn.CanonicalID(member); !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "member must be a UUID")
			return
		}
		dates, err := signInsSpec.ParseDateRange(q, "date")
		if httpanswer.ListQueryProblem(w, err) {
			return
		}
		opt, err := signInsSpec.ParseSortQuery(q)
		if httpanswer.ListQueryProblem(w, err) {
			return
		}
		cursor, err := pagination.DecodeFor(q.Get("cursor"), pagination.BindTenant(pagination.ListPeopleSignIns, tid), opt.Sort.String(), opt.Kind)
		if httpanswer.ListQueryProblem(w, err) {
			return
		}
		size, ok := httpanswer.PageSize(w, q.Get("page_size"))
		if !ok || !reaches(w, r, log, a, member) {
			return
		}
		from, to := firstDate, lastDate
		if dates.From != nil {
			from = *dates.From
		}
		if dates.To != nil {
			to = *dates.To
		}
		page, err := a.Queries.SignIns.Handle(r.Context(), signin.ListQuery{
			TenantID: tid, Member: member, From: a.Queries.DayRegister.DayStart(from), Until: a.Queries.DayRegister.DayStart(to.AddDate(0, 0, 1)),
			Cursor: cursor, PageSize: size,
		})
		if err != nil {
			answerError(w, r, log, "list sign-ins", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, ListSignInsResponse{Items: signInDtos(page.Items), HasMore: page.HasMore, NextCursor: page.NextCursor})
	})
}

// dayDetail adds the date's corrections and sign-ins to a stored day.
func dayDetail(ctx context.Context, a app.Application, tid tenancy.ID, v query.DayView) (AttendanceDayDetailDto, error) {
	corrections, err := a.Queries.ListCorrections.Handle(ctx, query.ListCorrectionsQuery{
		TenantID: tid, Members: []string{v.Member}, From: v.BusinessDate, To: v.BusinessDate, PageSize: pagination.MaxPageSize,
	})
	if err != nil {
		return AttendanceDayDetailDto{}, err
	}
	from := a.Queries.DayRegister.DayStart(v.BusinessDate)
	signIns, err := a.Queries.SignIns.Handle(ctx, signin.ListQuery{
		TenantID: tid, Member: v.Member, From: from, Until: from.Add(24 * time.Hour), PageSize: pagination.MaxPageSize,
	})
	if err != nil {
		return AttendanceDayDetailDto{}, err
	}
	names, _, err := memberNames(ctx, a, tid)
	if err != nil {
		return AttendanceDayDetailDto{}, err
	}
	out := AttendanceDayDetailDto{AttendanceDayDto: dayDto(v), Corrections: []CorrectionDto{}, SignIns: signInDtos(signIns.Items)}
	for _, s := range corrections.Items {
		out.Corrections = append(out.Corrections, correctionDto(s, names))
	}
	return out, nil
}

// boxMembers narrows the list to the box asked for.
func boxMembers(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, in *query.ListCorrectionsQuery, box string, everyone []string) bool {
	var err error
	switch box {
	case "", "mine":
		own, ok := callerMember(w, r)
		if !ok {
			return false
		}
		in.Members = []string{own}
	case "all":
		in.Members, err = readable(r.Context(), a)
	case "to_decide":
		in.State = correction.Pending
		in.Members, err = covered(r.Context(), a, in.TenantID, everyone)
	default:
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "box must be mine, all or to_decide")
		return false
	}
	if err != nil {
		answerError(w, r, log, "list corrections", err)
		return false
	}
	return true
}
