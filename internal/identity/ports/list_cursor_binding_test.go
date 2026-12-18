package ports_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pagination/bindtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
)

// LF-SB-2: every list binds its cursors to its key and the caller's tenant, so one of another tenant or another list is 400 invalid_cursor.
func TestListUsers_RefusesACursorOfAnotherTenantOrList(t *testing.T) {
	t.Parallel()
	repo := membershiptest.NewFakeRepository()
	newBodyMembership(t, repo, azOther)
	a := statusListApp(t, repo, &handoverProbe{})
	claims := azClaims(permission.IdentityPermissions.Users.View)
	bindtest.ForTenant(t, pagination.ListIdentityUsers, claims.TenantID,
		func(t *testing.T, b pagination.Binding) string {
			token, err := pagination.Encode(pagination.Cursor{SortValue: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC), ID: uuid.NewString()}, b)
			require.NoError(t, err)
			return token
		},
		func(cursor string) *httptest.ResponseRecorder {
			return azServeApp(t, a, claims, http.MethodGet, "/api/v1/users?cursor="+url.QueryEscape(cursor), "")
		})
}
