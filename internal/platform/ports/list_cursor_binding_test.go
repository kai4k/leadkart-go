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

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pagination/bindtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/contactupload"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/ports"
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

type catalogueRows struct{ rows []query.CatalogueLead }

func (c catalogueRows) ListCatalogue(_ context.Context, _ listquery.Sort, _ query.CatalogueFilter, _ pagination.Cursor, limit int) ([]query.CatalogueLead, error) {
	return c.rows[:min(limit, len(c.rows))], nil
}

func (catalogueRows) GetCatalogueLead(context.Context, platformlead.ID) (query.CatalogueLeadDetail, error) {
	return query.CatalogueLeadDetail{}, nil
}

// openBudget allows every chunk.
type openBudget struct{}

func (openBudget) Allow(string) (bool, time.Duration) { return true, 0 }

type uploadRows struct{ rows []query.UploadRecord }

func (uploadRows) GetUpload(context.Context, contactupload.ID) (query.UploadRecord, error) {
	return query.UploadRecord{}, contactupload.ErrNotFound
}

func (u uploadRows) ListUploads(_ context.Context, _ listquery.Sort, _ pagination.Cursor, limit int) ([]query.UploadRecord, error) {
	return u.rows[:min(limit, len(u.rows))], nil
}

func TestListCatalogue_RefusesACursorOfAnotherListOrScope(t *testing.T) {
	t.Parallel()
	sealPlatformSpecs(t)
	a, _, _ := buildApp(t)
	at := time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)
	a.Queries.ListCatalogue = query.NewListCatalogueHandler(catalogueRows{rows: []query.CatalogueLead{{ID: uuid.NewString(), LastVerifiedAt: at}, {ID: uuid.NewString(), LastVerifiedAt: at}}})
	mux := wireMux(t, platformClaims([]string{permission.IdentityPermissions.PlatformMarketplaceCatalogue.Manage}), a)
	get := func(cursor string) *httptest.ResponseRecorder {
		return doRequest(t, mux, "GET", "/api/v1/platform/catalogue/leads?page_size=1&cursor="+url.QueryEscape(cursor), nil)
	}
	bindtest.ForPlatform(t, pagination.ListPlatformCatalogueLeads,
		func(t *testing.T) string { return bindtest.NextCursor(t, get("")) },
		func(t *testing.T, b pagination.Binding) string {
			token, err := pagination.Encode(pagination.Cursor{Key: "last_verified_at:desc", SortValue: at, ID: uuid.NewString()}, b)
			require.NoError(t, err)
			return token
		},
		get)
}

func TestListContactUploads_RefusesACursorOfAnotherListOrScope(t *testing.T) {
	t.Parallel()
	sealPlatformSpecs(t)
	a, _, _ := buildApp(t)
	at := time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)
	rec := func() query.UploadRecord {
		return query.UploadRecord{Upload: contactupload.Snapshot{ID: contactupload.ID(uuid.NewString()), FileName: "a.xlsx", UploadedAt: at}}
	}
	a.Queries.ListUploads = query.NewListUploadsHandler(uploadRows{rows: []query.UploadRecord{rec(), rec()}})
	mux := http.NewServeMux()
	ports.AddUploadRoutes(mux, silentLog(), a, openBudget{}, &fakeVerifier{claims: platformClaims([]string{permission.IdentityPermissions.PlatformUnverifiedContacts.Manage})}, alwaysFresh{})
	get := func(cursor string) *httptest.ResponseRecorder {
		return doRequest(t, mux, "GET", "/api/v1/platform/contact-uploads?page_size=1&cursor="+url.QueryEscape(cursor), nil)
	}
	bindtest.ForPlatform(t, pagination.ListPlatformContactUploads,
		func(t *testing.T) string { return bindtest.NextCursor(t, get("")) },
		func(t *testing.T, b pagination.Binding) string {
			token, err := pagination.Encode(pagination.Cursor{Key: "uploaded_at:desc", SortValue: at, ID: uuid.NewString()}, b)
			require.NoError(t, err)
			return token
		},
		get)
}
