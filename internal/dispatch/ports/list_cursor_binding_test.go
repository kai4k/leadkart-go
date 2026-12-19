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

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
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

// threeNotes is a company with three consignment notes.
type threeNotes struct{}

func (threeNotes) ListNotes(context.Context, tenant.ID, query.NoteListFilter, listquery.Sort, pagination.Cursor, int) (query.NoteScan, error) {
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	rows := make([]query.ConsignmentNoteView, 3)
	for i := range rows {
		rows[i] = query.ConsignmentNoteView{ID: uuid.NewString(), CreatedAt: at.Add(-time.Duration(i) * time.Hour)}
	}
	return query.NoteScan{Rows: rows}, nil
}

// LF-SB-2: every list binds its cursors to its key and the caller's tenant, so one of another tenant or another list is 400 invalid_cursor.
func TestListNotes_RefusesACursorOfAnotherTenantOrList(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	tid := uuid.NewString()
	a := app.Application{Queries: app.Queries{ListConsignmentNotes: query.NewListConsignmentNotesPageHandler(threeNotes{}, fakeAssignments{}, noTeam{}, noCustomers{}, utcDay{})}}
	claims := &jwt.Claims{MembershipID: uuid.NewString(), TenantID: tid, TenantSlug: "acme",
		Permissions: []string{permission.IdentityPermissions.Dispatch.ConsignmentNotes.Read, permission.IdentityPermissions.Orders.Orders.ReadAll}}
	get := func(cursor string) *httptest.ResponseRecorder {
		ctx := tenancy.WithID(authn.WithClaims(t.Context(), claims), tenancy.ID(tid))
		r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/?page_size=1&cursor="+url.QueryEscape(cursor), http.NoBody)
		rec := httptest.NewRecorder()
		listNotes(rec, r, log, a, tenant.ID(tid))
		return rec
	}
	bindtest.ForTenant(t, pagination.ListDispatchConsignmentNotes, tid,
		func(t *testing.T) string { return bindtest.NextCursor(t, get("")) },
		func(t *testing.T, b pagination.Binding) string {
			token, err := pagination.Encode(pagination.Cursor{Key: "created:desc", SortValue: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC), ID: uuid.NewString()}, b)
			require.NoError(t, err)
			return token
		},
		get)
}

type noTeam struct{}

func (noTeam) Subtree(context.Context, tenancy.ID, string) ([]hierarchy.Node, error) { return nil, nil }

type noCustomers struct{}

func (noCustomers) SearchByName(context.Context, tenancy.ID, string, int) ([]string, error) {
	return nil, nil
}

func (noCustomers) SearchByNameAssignedTo(context.Context, tenancy.ID, string, []string, int) ([]string, error) {
	return nil, nil
}

type utcDay struct{}

func (utcDay) OffsetMinutes(context.Context, tenant.ID) (int, error) { return 0, nil }
