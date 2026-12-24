package ports_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pagination/bindtest"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// LF-SB-2: every list binds its cursors to its key and the caller's tenant, so one of another tenant or another list is 400 invalid_cursor.
func TestListUsers_RefusesACursorOfAnotherTenantOrList(t *testing.T) {
	t.Parallel()
	repo := membershiptest.NewFakeRepository()
	newBodyMembership(t, repo, azOther)
	second, err := membership.New(memberid.ID(uuid.NewString()), person.ID(uuid.NewString()), tenancy.ID(azTenant), "", bodyNow) // two members: a page of one has a next page
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), second))
	a := statusListApp(t, repo, &handoverProbe{})
	claims := azClaims(permission.IdentityPermissions.Users.View)
	get := func(cursor string) *httptest.ResponseRecorder {
		return azServeApp(t, a, claims, http.MethodGet, "/api/v1/users?page_size=1&cursor="+url.QueryEscape(cursor), "")
	}
	bindtest.ForTenant(t, pagination.ListIdentityUsers, claims.TenantID,
		func(t *testing.T) string { return bindtest.NextCursor(t, get("")) },
		func(t *testing.T, b pagination.Binding) string {
			token, err := pagination.Encode(pagination.Cursor{Key: "added:desc", SortValue: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC), ID: uuid.NewString()}, b)
			require.NoError(t, err)
			return token
		},
		get)
}

// threeEvents is a person's activity feed of three audit events.
type threeEvents struct{ audit.Reader }

func (threeEvents) ListByUser(_ context.Context, _ uuid.UUID, _ time.Time, _ uuid.UUID, _ int32) ([]audit.Entry, error) {
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	rows := make([]audit.Entry, 3)
	for i := range rows {
		rows[i] = audit.Entry{ID: uuid.New(), Action: "x", OccurredAtUTC: at.Add(-time.Duration(i) * time.Hour)}
	}
	return rows, nil
}

// "My activity" is a person's own list across companies, so its cursor binds the person, not a company: the one the list issued opens for that
// person, and one of another person, of a company or of another list is 400 invalid_cursor.
func TestListMyActivity_RefusesACursorOfAnotherPersonOrList(t *testing.T) {
	t.Parallel()
	a := app.Application{Queries: app.Queries{ListAuditEventsByUser: query.NewListAuditEventsByUserHandler(threeEvents{})}}
	claims := azClaims()
	get := func(cursor string) *httptest.ResponseRecorder {
		return azServeApp(t, a, claims, http.MethodGet, "/api/v1/auth/me/activity?page_size=1&cursor="+url.QueryEscape(cursor), "")
	}
	bindtest.ForPerson(t, pagination.ListIdentityMyAuditEvents, claims.Subject,
		func(t *testing.T) string { return bindtest.NextCursor(t, get("")) },
		func(t *testing.T, b pagination.Binding) string {
			token, err := pagination.Encode(pagination.Cursor{SortValue: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC), ID: uuid.NewString()}, b)
			require.NoError(t, err)
			return token
		},
		get)
}
