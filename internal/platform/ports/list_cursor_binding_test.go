package ports_test

import (
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pagination/bindtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
)

// LF-SB-2: every list binds its cursors to its key (and a company's to its tenant), so one of another tenant, another list or another scope is
// 400 invalid_cursor.
func TestBrowse_RefusesACursorOfAnotherTenantOrList(t *testing.T) {
	t.Parallel()
	a, _, _ := browseApp(t)
	claims := tenantClaims(browseClaims())
	mux := wireMux(t, claims, a)
	n := int64(2)
	bindtest.ForTenant(t, pagination.ListPlatformMarketplaceLeads, claims.TenantID,
		nil, // the cursor is minted by the Postgres reader: see bindtest.Page1
		func(t *testing.T, b pagination.Binding) string {
			token, err := pagination.Encode(pagination.Cursor{Key: "order_value:desc", SortValue: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC), Num: &n, ID: uuid.NewString()}, b)
			require.NoError(t, err)
			return token
		},
		func(cursor string) *httptest.ResponseRecorder {
			return doRequest(t, mux, "GET", "/api/v1/marketplace/leads?sort=order_value:desc&cursor="+url.QueryEscape(cursor), nil)
		})
}

func TestListUnverifiedContacts_RefusesACursorOfAnotherListOrScope(t *testing.T) {
	t.Parallel()
	sealPlatformSpecs(t)
	a, _, _ := buildApp(t)
	a.Queries.ListUnverifiedContacts = query.NewListUnverifiedContactsHandler(&contactLister{}, func() time.Time { return time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC) })
	mux := wireMux(t, platformClaims([]string{permission.IdentityPermissions.PlatformUnverifiedContacts.Manage}), a)
	bindtest.ForPlatform(t, pagination.ListPlatformUnverifiedContacts,
		nil, // the cursor is minted by the walk of the contacts query over its reader: see bindtest.Page1
		func(t *testing.T, b pagination.Binding) string {
			token, err := pagination.Encode(pagination.Cursor{Key: "created_at:asc", SortValue: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC), ID: uuid.NewString()}, b)
			require.NoError(t, err)
			return token
		},
		func(cursor string) *httptest.ResponseRecorder {
			return doRequest(t, mux, "GET", "/api/v1/platform/unverified-contacts?cursor="+url.QueryEscape(cursor), nil)
		})
}
