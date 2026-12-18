package ports

import (
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pagination/bindtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog/importlogtest"
)

// LF-SB-2: every list binds its cursors to its key and the caller's tenant, so one of another tenant or another list is 400 invalid_cursor.
func TestImportsHTTP_ListRefusesACursorOfAnotherTenantOrList(t *testing.T) {
	t.Parallel()
	repo := importlogtest.NewFakeRepository()
	for i := range 2 { // two imports: a page of one has a next page
		at := httpNow.Add(-time.Duration(i+1) * time.Hour)
		repo.Seed(importlog.UnmarshalFromDB(tenant.ID(httpTenant), importlog.ID(uuid.NewString()), "users", "users.xlsx", importlog.Actor{MembershipID: httpActor}, at, at, 1, 0, importlog.StatusDone))
	}
	h := handleListImports(silentLogFn(), appOver(repo))
	get := func(cursor string) *httptest.ResponseRecorder {
		return serve(t, h, memberClaims(true), "/api/v1/imports?kind=users&page_size=1&cursor="+url.QueryEscape(cursor), "")
	}
	bindtest.ForTenant(t, pagination.ListImportsImports, httpTenant,
		func(t *testing.T) string { return bindtest.NextCursor(t, get("")) },
		func(t *testing.T, b pagination.Binding) string {
			token, err := pagination.Encode(pagination.Cursor{SortValue: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC), ID: uuid.NewString()}, b)
			require.NoError(t, err)
			return token
		},
		get)
}
