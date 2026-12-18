package ports

import (
	"context"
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
	"github.com/leadkart/leadkart-go/internal/dispatch/app"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// noNotes is a company with no consignment notes.
type noNotes struct{}

func (noNotes) ListNotes(context.Context, tenant.ID, query.NoteListFilter, pagination.Cursor, int) ([]query.ConsignmentNoteView, error) {
	return nil, nil
}

// LF-SB-2: every list binds its cursors to its key and the caller's tenant, so one of another tenant or another list is 400 invalid_cursor.
func TestListNotes_RefusesACursorOfAnotherTenantOrList(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	tid := uuid.NewString()
	a := app.Application{Queries: app.Queries{ListConsignmentNotes: query.NewListConsignmentNotesPageHandler(noNotes{}, fakeAssignments{})}}
	claims := &jwt.Claims{MembershipID: uuid.NewString(), TenantID: tid, TenantSlug: "acme",
		Permissions: []string{permission.IdentityPermissions.Dispatch.ConsignmentNotes.Read, permission.IdentityPermissions.Orders.Orders.ReadAll}}
	bindtest.ForTenant(t, pagination.ListDispatchConsignmentNotes, tid,
		func(t *testing.T, b pagination.Binding) string {
			token, err := pagination.Encode(pagination.Cursor{SortValue: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC), ID: uuid.NewString()}, b)
			require.NoError(t, err)
			return token
		},
		func(cursor string) *httptest.ResponseRecorder {
			ctx := tenancy.WithID(authn.WithClaims(t.Context(), claims), tenancy.ID(tid))
			r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/?cursor="+url.QueryEscape(cursor), http.NoBody)
			rec := httptest.NewRecorder()
			listNotes(rec, r, log, a, tenant.ID(tid))
			return rec
		})
}
