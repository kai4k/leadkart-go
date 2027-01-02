package ports

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/notifications/app"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/app/query"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// AddRoutes registers Notifications HTTP handlers (Mat Ryer 2024 NewServer).
//
// Routes (all under /api/v1/notifications/, recipient = caller's membership):
//
//	GET  /api/v1/notifications                          inbox (cursor-paginated)
//	GET  /api/v1/notifications/unread-count             badge count
//	POST /api/v1/notifications/read-all                 bulk mark-read
//	POST /api/v1/notifications/{notificationId}/read    mark one read
//	POST /api/v1/notifications/{notificationId}/dismiss dismiss one
//	GET  /api/v1/notifications/preferences              the caller's setting of every category
//	PUT  /api/v1/notifications/preferences/{categoryId}   switch a category off or on
//
// Per-handler permission gates: reading your own inbox and preferences needs none; the
// state-change actions = notifications.inbox.manage. Recipient scoping (you see
// only YOUR inbox) is enforced in the query, not by permission.
func AddRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator) {
	if verifier == nil || stampValidator == nil {
		return
	}
	// The caller's own inbox needs no permission. These routes ignore X-Tenant-Id (scope_policy.go).
	signedIn := authn.RequireFreshStamp(verifier, stampValidator)
	manage := authn.RequirePermission(verifier, stampValidator, permission.IdentityPermissions.Notifications.Inbox.Manage)

	mux.Handle("GET /api/v1/notifications", signedIn(handleListInbox(log, a)))
	mux.Handle("GET /api/v1/notifications/unread-count", signedIn(handleUnreadCount(log, a)))
	mux.Handle("GET /api/v1/notifications/preferences", signedIn(handlePreferences(log, a)))
	mux.Handle("PUT /api/v1/notifications/preferences/{categoryId}", manage(handleSetPreference(log, a)))
	mux.Handle("POST /api/v1/notifications/read-all", manage(handleMarkAllRead(log, a)))
	mux.Handle("POST /api/v1/notifications/{notificationId}/read", manage(handleMarkRead(log, a)))
	mux.Handle("POST /api/v1/notifications/{notificationId}/dismiss", manage(handleDismiss(log, a)))
}

// ----- Handlers -------------------------------------------------------------

func handleListInbox(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recipient, tid, ok := callerContext(w, r)
		if !ok {
			return
		}
		params := r.URL.Query()
		cursor, err := pagination.Decode(params.Get("cursor"), pagination.BindTenant(pagination.ListNotificationsInbox, tid))
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidCursor, err.Error())
			return
		}
		pageSize, ok := httpanswer.PageSize(w, params.Get("page_size")) // the one rule of every list
		if !ok {
			return
		}
		var filter notification.ListFilter
		if s := strings.TrimSpace(params.Get("state")); s != "" {
			st, perr := notification.ParseState(s)
			if perr != nil {
				httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidState, perr.Error())
				return
			}
			filter.State = st
		}
		for _, s := range params["category"] {
			if s = strings.TrimSpace(s); s == "" {
				continue
			}
			cat, perr := notification.ParseCategory(s)
			if perr != nil {
				httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidCategory, perr.Error())
				return
			}
			filter.Categories = append(filter.Categories, cat)
		}
		// INB-C1: the inbox lists the live notifications; `include=dismissed` adds the dismissed ones
		switch s := strings.TrimSpace(params.Get("include")); s {
		case "":
		case "dismissed":
			filter.IncludeDismissed = true
		default:
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidInclude, "include must be dismissed")
			return
		}
		page, err := a.Queries.ListInbox.Handle(r.Context(), query.ListInboxQuery{
			TenantID:              tid,
			RecipientMembershipID: recipient,
			Filter:                filter,
			Cursor:                cursor,
			PageSize:              pageSize,
		})
		if err != nil {
			log.ErrorContext(r.Context(), "notifications: list inbox", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		out := ListNotificationsResponse{
			Items:      make([]NotificationDto, 0, len(page.Items)),
			HasMore:    page.HasMore,
			NextCursor: page.NextCursor,
		}
		for _, v := range page.Items {
			out.Items = append(out.Items, viewToDto(v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

func handleUnreadCount(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recipient, tid, ok := callerContext(w, r)
		if !ok {
			return
		}
		n, err := a.Queries.UnreadCount.Handle(r.Context(), query.UnreadCountQuery{
			TenantID:              tid,
			RecipientMembershipID: recipient,
		})
		if err != nil {
			log.ErrorContext(r.Context(), "notifications: unread count", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, UnreadCountResponse{UnreadCount: n.Count, LatestID: n.LatestID})
	})
}

func handleMarkRead(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recipient, tid, ok := callerContext(w, r)
		if !ok {
			return
		}
		id, ok := parseNotificationID(w, r)
		if !ok {
			return
		}
		err := a.Commands.MarkRead.Handle(r.Context(), command.MarkNotificationReadCommand{
			TenantID:              tid,
			NotificationID:        id,
			RecipientMembershipID: recipient,
		})
		mapMutationErr(w, log, r, err, "mark read")
	})
}

func handleDismiss(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recipient, tid, ok := callerContext(w, r)
		if !ok {
			return
		}
		id, ok := parseNotificationID(w, r)
		if !ok {
			return
		}
		err := a.Commands.Dismiss.Handle(r.Context(), command.DismissNotificationCommand{
			TenantID:              tid,
			NotificationID:        id,
			RecipientMembershipID: recipient,
		})
		mapMutationErr(w, log, r, err, "dismiss")
	})
}

func handleMarkAllRead(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recipient, tid, ok := callerContext(w, r)
		if !ok {
			return
		}
		res, err := a.Commands.MarkAllRead.Handle(r.Context(), command.MarkAllReadCommand{
			TenantID:              tid,
			RecipientMembershipID: recipient,
		})
		if err != nil {
			log.ErrorContext(r.Context(), "notifications: mark all read", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, MarkAllReadResponse{MarkedRead: res.MarkedRead})
	})
}

func handlePreferences(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		member, tid, ok := callerContext(w, r)
		if !ok {
			return
		}
		prefs, err := a.Queries.CategoryPreferences.Handle(r.Context(), query.CategoryPreferencesQuery{TenantID: tid, MembershipID: member})
		if err != nil {
			log.ErrorContext(r.Context(), "notifications: preferences", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		out := PreferencesResponse{Items: make([]PreferenceDto, 0, len(prefs))}
		for _, p := range prefs {
			out.Items = append(out.Items, PreferenceDto{Category: p.Category, Muted: p.Muted, Mutable: p.Mutable})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

func handleSetPreference(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		member, tid, ok := callerContext(w, r)
		if !ok {
			return
		}
		var req SetPreferenceRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Muted == nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidPreference, "body must be {\"muted\": true or false}")
			return
		}
		err := a.Commands.SetCategoryMuted.Handle(r.Context(), command.SetCategoryMutedCommand{
			TenantID: tid, MembershipID: member,
			Category: notification.Category(r.PathValue("categoryId")), Muted: *req.Muted,
		})
		switch {
		case err == nil:
			w.WriteHeader(http.StatusNoContent)
		case errors.Is(err, notification.ErrInvalid):
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidCategory, err.Error())
		default:
			log.ErrorContext(r.Context(), "notifications: set preference", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
		}
	})
}

// ----- Helpers --------------------------------------------------------------

// callerContext resolves the caller's recipient membership + tenant, writing a
// 401 and returning ok=false when either is missing. Returns the membership id
// (not the raw claims) so this package needs no identity/app dependency.
func callerContext(w http.ResponseWriter, r *http.Request) (memberid.ID, tenancy.ID, bool) {
	c, ok := authn.ClaimsFromContext(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
		return "", "", false
	}
	effTenant, ok := authn.EffectiveTenantID(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
		return "", "", false
	}
	tid := tenancy.ID(effTenant)
	return memberid.ID(c.MembershipID), tid, true
}

func parseNotificationID(w http.ResponseWriter, r *http.Request) (notification.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("notificationId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidNotificationID, "notificationId must be a UUID")
		return "", false
	}
	return notification.ID(id), true
}

func mapMutationErr(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error, op string) {
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, notification.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeNotificationNotFound, "")
	case errors.Is(err, notification.ErrInvalidTransition):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeInvalidTransition, err.Error())
	default:
		log.ErrorContext(r.Context(), "notifications: "+op, "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
	}
}

func viewToDto(v query.NotificationView) NotificationDto {
	var target *NotificationTargetDto
	if v.TargetKind != "" {
		target = &NotificationTargetDto{Kind: v.TargetKind, ID: v.TargetID}
	}
	return NotificationDto{
		Target:           target,
		ID:               v.ID,
		Category:         v.Category,
		Title:            v.Title,
		Body:             v.Body,
		State:            v.State,
		SourceModule:     v.SourceModule,
		SourceEntityType: v.SourceEntityType,
		SourceEntityID:   v.SourceEntityID,
		DeepLink:         v.DeepLink,
		CreatedAt:        v.CreatedAtUTC,
		ReadAt:           v.ReadAtUTC,
		DismissedAt:      v.DismissedAtUTC,
	}
}
