package ports

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

// parseFollowUps reads a GET /api/v1/crm/reminders query through the sealed follow-ups spec. The caller's own
// lead scope, `responsible=me` and the paging are the handler's. Every refusal is a *listquery.Error, a
// pagination.ErrInvalidCursor or a *filterRefusal (answered like the leads list's).
func parseFollowUps(q url.Values, tid tenancy.ID) (query.ListFollowUpsQuery, error) {
	var out query.ListFollowUpsQuery
	if _, ok := q["assignee"]; ok {
		return out, refusal(listquery.CodeInvalidFilter, "assignee is not a filter any more: use owner and team")
	}
	var err error
	if out.Due, err = oneValue(followUpsList, q, "due", func(s string) bool { return slices.Contains(query.DueBuckets(), s) }); err != nil {
		return out, err
	}
	if out.DueDays, err = followUpsList.ParseDateRange(q, "due"); err != nil {
		return out, err
	}
	types, err := followUpsList.Multi(q, "type", func(s string) bool { _, e := reminder.ParseType(s); return e == nil })
	if err != nil {
		return out, err
	}
	out.Types = types
	if out.Owners, err = followUpsList.Owners(q); err != nil {
		return out, err
	}
	if out.Owners.Unassigned {
		return out, refusal(listquery.CodeInvalidFilter, "owner=none: a reminder always reminds a member")
	}
	if out.Name, err = followUpsList.PrefixQuery(q, "name", 1, 200); err != nil {
		return out, err
	}
	phone, err := followUpsList.PhoneQuery(q, "phone")
	if err != nil {
		return out, err
	}
	out.Phone = phone.Digits
	if out.Name != "" && out.Phone != "" {
		return out, refusal(listquery.CodeInvalidFilter, "name and phone are searched one at a time")
	}
	if raw := q.Get("lead_id"); raw != "" {
		canon, ok := authn.CanonicalID(raw)
		if !ok {
			return out, &filterRefusal{code: errCodeInvalidLeadID, msg: "lead_id must be a UUID"}
		}
		out.LeadID = canon
	}
	opt, err := followUpsList.ParseSortQueryFor("", q)
	if err != nil {
		return out, err
	}
	out.Sort = opt.Sort
	out.Cursor, err = pagination.DecodeFor(q.Get("cursor"), pagination.BindTenant(pagination.ListCrmFollowUps, tid), out.Sort.String(), opt.Kind)
	return out, err
}

// listRemindersRequest reads the worklist's query with the caller's scope, for the list and its export; it has
// answered the request when it returns false.
func listRemindersRequest(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application) (query.ListFollowUpsQuery, bool) {
	c, ok := authn.ClaimsFromContext(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
		return query.ListFollowUpsQuery{}, false
	}
	effTenant, ok := authn.EffectiveTenantID(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
		return query.ListFollowUpsQuery{}, false
	}
	params := r.URL.Query()
	pageSize, ok := httpanswer.PageSize(w, params.Get("page_size"))
	if !ok {
		return query.ListFollowUpsQuery{}, false
	}
	req, err := parseFollowUps(params, tenancy.ID(effTenant))
	if err != nil {
		if fr, ok := errors.AsType[*filterRefusal](err); ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, fr.code, fr.msg)
			return query.ListFollowUpsQuery{}, false
		}
		if !httpanswer.ListQueryProblem(w, err) {
			log.ErrorContext(r.Context(), "crm: list follow-ups query", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
		}
		return query.ListFollowUpsQuery{}, false
	}
	switch strings.TrimSpace(params.Get("responsible")) {
	case "":
	case "me":
		// ADR 0076 L4: until a leaver's lead is reassigned, their reminders reach the nearest active
		// manager: mine, plus those whose custody projection names me.
		req.Mine = noAssignee
		if canon, ok := authn.CanonicalID(c.MembershipID); ok {
			req.Mine = canon
		}
	default:
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidResponsible, "responsible must be me")
		return query.ListFollowUpsQuery{}, false
	}
	if req.LeadScope, ok = scopeOr500(w, r, log, a); !ok {
		return query.ListFollowUpsQuery{}, false
	}
	req.TenantID, req.PageSize = tenancy.ID(effTenant), pageSize
	return req, true
}

// handleListReminders is GET /api/v1/crm/reminders: the follow-ups worklist, the pending reminders of the
// caller's lead scope (a reminder is visible exactly when its lead is, ADR 0076 V6) in due order, each naming
// its lead. `owner` and `team` name the member a reminder reminds and only narrow further.
func handleListReminders(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, ok := listRemindersRequest(w, r, log, a)
		if !ok {
			return
		}
		page, err := a.Queries.ListFollowUps.Handle(r.Context(), req)
		switch {
		case errors.Is(err, query.ErrSearchTooBroad):
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeSearchTooBroad, "the search names too many leads: type more of the name or number")
			return
		case err != nil:
			log.ErrorContext(r.Context(), "crm: list follow-ups", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		out := ListRemindersResponse{Items: make([]ReminderDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor, Sort: req.Sort.String()}
		for _, rem := range page.Items {
			out.Items = append(out.Items, reminderToDto(rem))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}
