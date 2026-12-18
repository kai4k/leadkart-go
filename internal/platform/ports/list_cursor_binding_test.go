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
	a, m, _ := browseApp(t)
	m.Leads = []query.MarketplaceLead{sampleLead("01a285f2-17a8-7b55-a0a4-415d907a57fc"), sampleLead("01a285f2-17a8-7b56-a0a4-415d907a57fc")} // a page of one has a next page
	claims := tenantClaims(browseClaims())
	mux := wireMux(t, claims, a)
	n := int64(2)
	get := func(cursor string) *httptest.ResponseRecorder {
		return doRequest(t, mux, "GET", "/api/v1/marketplace/leads?page_size=1&sort=order_value:desc&cursor="+url.QueryEscape(cursor), nil)
	}
	bindtest.ForTenant(t, pagination.ListPlatformMarketplaceLeads, claims.TenantID,
		func(t *testing.T) string { return bindtest.NextCursor(t, get("")) },
		func(t *testing.T, b pagination.Binding) string {
			token, err := pagination.Encode(pagination.Cursor{Key: "order_value:desc", SortValue: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC), Num: &n, ID: uuid.NewString()}, b)
			require.NoError(t, err)
			return token
		},
		get)
}

func TestListUnverifiedContacts_RefusesACursorOfAnotherListOrScope(t *testing.T) {
	t.Parallel()
	sealPlatformSpecs(t)
	a, _, _ := buildApp(t)
	lister := &contactLister{resume: &query.ContactResume{At: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC), ID: uuid.NewString()}} // a read that stopped at its budget resumes: the page has a cursor
	a.Queries.ListUnverifiedContacts = query.NewListUnverifiedContactsHandler(lister, func() time.Time { return time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC) })
	mux := wireMux(t, platformClaims([]string{permission.IdentityPermissions.PlatformUnverifiedContacts.Manage}), a)
	get := func(cursor string) *httptest.ResponseRecorder {
		return doRequest(t, mux, "GET", "/api/v1/platform/unverified-contacts?cursor="+url.QueryEscape(cursor), nil)
	}
	bindtest.ForPlatform(t, pagination.ListPlatformUnverifiedContacts,
		func(t *testing.T) string { return bindtest.NextCursor(t, get("")) },
		func(t *testing.T, b pagination.Binding) string {
			token, err := pagination.Encode(pagination.Cursor{Key: "created_at:asc", SortValue: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC), ID: uuid.NewString()}, b)
			require.NoError(t, err)
			return token
		},
		get)
}
