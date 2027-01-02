package ports

import (
	"encoding/json"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pagination/bindtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/notifications/app"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/app/query"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification/notificationtest"
	"github.com/stretchr/testify/require"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// LF-SB-2: every list binds its cursors to its key and the caller's tenant, so one of another tenant or another list is 400 invalid_cursor.
func TestHandleListInbox_RefusesACursorOfAnotherTenantOrList(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := app.Application{Queries: app.Queries{ListInbox: query.NewListInboxHandler(notificationtest.NewFakeRepository())}}
	tid := uuid.NewString()
	claims := &jwt.Claims{MembershipID: uuid.NewString(), TenantID: tid, TenantSlug: "acme"}
	bindtest.ForTenant(t, pagination.ListNotificationsInbox, tid,
		nil, // the cursor is minted by the Postgres reader: see bindtest.Page1
		func(t *testing.T, b pagination.Binding) string {
			token, err := pagination.Encode(pagination.Cursor{SortValue: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC), ID: uuid.NewString()}, b)
			require.NoError(t, err)
			return token
		},
		func(cursor string) *httptest.ResponseRecorder {
			ctx := tenancy.WithID(authn.WithClaims(t.Context(), claims), tenancy.ID(tid))
			rec := httptest.NewRecorder()
			handleListInbox(log, a).ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/?cursor="+url.QueryEscape(cursor), http.NoBody))
			return rec
		})
}

// Path ids are canonicalised before they reach a command: any spelling
// uuid.Parse accepts comes out lowercase-hyphenated.
func TestPathIDParsers_Canonical(t *testing.T) {
	t.Parallel()
	const canon = "0190a000-0000-7000-8000-0000000000ab"
	tests := []struct {
		name  string
		parse func(w http.ResponseWriter, r *http.Request) (string, bool)
		param string
	}{
		{"notificationId", func(w http.ResponseWriter, r *http.Request) (string, bool) {
			id, ok := parseNotificationID(w, r)
			return string(id), ok
		}, "notificationId"},
	}
	for _, tc := range tests {
		for _, in := range []string{canon, strings.ToUpper(canon), "urn:uuid:" + canon, "{" + canon + "}", strings.ReplaceAll(canon, "-", "")} {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
			r.SetPathValue(tc.param, in)
			got, ok := tc.parse(httptest.NewRecorder(), r)
			if !ok || got != canon {
				t.Errorf("%s(%q) = %q, %v; want %q, true", tc.name, in, got, ok, canon)
			}
		}
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		r.SetPathValue(tc.param, "nope")
		rec := httptest.NewRecorder()
		if _, ok := tc.parse(rec, r); ok || rec.Code != http.StatusBadRequest {
			t.Errorf("%s(nope): ok=%v status=%d, want false 400", tc.name, ok, rec.Code)
		}
	}
}

// PBI-50: a member switches a category off and reads it back; a sign-in safety notice cannot be switched off.
func TestPreferences_MuteAndReadBack(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	repo := notificationtest.NewFakeRepository()
	a := app.Application{
		Commands: app.Commands{SetCategoryMuted: command.NewSetCategoryMutedHandler(repo, time.Now)},
		Queries:  app.Queries{CategoryPreferences: query.NewCategoryPreferencesHandler(repo)},
	}
	tid := uuid.NewString()
	ctx := tenancy.WithID(authn.WithClaims(t.Context(), &jwt.Claims{MembershipID: uuid.NewString(), TenantID: tid}), tenancy.ID(tid))
	put := func(category, body string) int {
		r := httptest.NewRequestWithContext(ctx, http.MethodPut, "/", strings.NewReader(body))
		r.SetPathValue("categoryId", category)
		rec := httptest.NewRecorder()
		handleSetPreference(log, a).ServeHTTP(rec, r)
		return rec.Code
	}

	require.Equal(t, http.StatusNoContent, put("new_lead", `{"muted":true}`))
	require.Equal(t, http.StatusBadRequest, put("account_security", `{"muted":true}`))
	require.Equal(t, http.StatusBadRequest, put("nonsense", `{"muted":true}`))
	require.Equal(t, http.StatusBadRequest, put("new_lead", `{}`), "muted is required")

	rec := httptest.NewRecorder()
	handlePreferences(log, a).ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/", http.NoBody))
	require.Equal(t, http.StatusOK, rec.Code)
	var out PreferencesResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	require.Contains(t, out.Items, PreferenceDto{Category: "new_lead", Muted: true, Mutable: true})
	require.Contains(t, out.Items, PreferenceDto{Category: "account_security", Muted: false, Mutable: false})
}

// PBI-103: a filter chip that stands for several categories asks for them all at once, so the server
// filters before it cuts the page.
func TestHandleListInbox_FiltersOnSeveralCategories(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	a := app.Application{Queries: app.Queries{ListInbox: query.NewListInboxHandler(repo)}}
	tid, mid := uuid.NewString(), uuid.NewString()
	for _, c := range []notification.Category{notification.CategoryLeadAssigned, notification.CategoryOrderConfirmed, notification.CategoryReminder} {
		n, err := notification.New(notification.NewInput{
			ID: notification.ID(ids.NewV7().String()), TenantID: tenancy.ID(tid), RecipientMembershipID: memberid.ID(mid),
			Category: c, Title: "t", Now: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC),
		})
		require.NoError(t, err)
		require.NoError(t, repo.Add(t.Context(), n))
	}
	claims := &jwt.Claims{MembershipID: mid, TenantID: tid, TenantSlug: "acme"}
	ctx := tenancy.WithID(authn.WithClaims(t.Context(), claims), tenancy.ID(tid))
	rec := httptest.NewRecorder()
	handleListInbox(slog.New(slog.NewTextHandler(io.Discard, nil)), a).ServeHTTP(rec,
		httptest.NewRequestWithContext(ctx, http.MethodGet, "/?category=lead_assigned&category=order_confirmed", http.NoBody))
	require.Equal(t, http.StatusOK, rec.Code)
	var out ListNotificationsResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	got := []string{}
	for _, item := range out.Items {
		got = append(got, item.Category)
	}
	require.ElementsMatch(t, []string{"lead_assigned", "order_confirmed"}, got)
}
