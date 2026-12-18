package ports

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pagination/bindtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/notifications/app"
	"github.com/leadkart/leadkart-go/internal/notifications/app/query"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification/notificationtest"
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
