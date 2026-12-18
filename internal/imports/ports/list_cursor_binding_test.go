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
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog/importlogtest"
)

// LF-SB-2: every list binds its cursors to its key and the caller's tenant, so one of another tenant or another list is 400 invalid_cursor.
func TestImportsHTTP_ListRefusesACursorOfAnotherTenantOrList(t *testing.T) {
	t.Parallel()
	h := handleListImports(silentLogFn(), appOver(importlogtest.NewFakeRepository()))
	bindtest.ForTenant(t, pagination.ListImportsImports, httpTenant,
		nil, // the cursor is minted by the Postgres reader: see bindtest.Page1
		func(t *testing.T, b pagination.Binding) string {
			token, err := pagination.Encode(pagination.Cursor{SortValue: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC), ID: uuid.NewString()}, b)
			require.NoError(t, err)
			return token
		},
		func(cursor string) *httptest.ResponseRecorder {
			return serve(t, h, memberClaims(true), "/api/v1/imports?kind=users&cursor="+url.QueryEscape(cursor), "")
		})
}
