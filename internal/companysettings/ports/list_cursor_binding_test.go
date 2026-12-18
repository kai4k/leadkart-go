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
	"github.com/leadkart/leadkart-go/internal/companysettings/app"
	"github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// noAccounts is a company with three bank accounts (the name is the fake's old one).
type noAccounts struct{}

func (noAccounts) ListPage(context.Context, tenant.ID, pagination.Cursor, int) ([]query.BankAccountView, error) {
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	rows := make([]query.BankAccountView, 3)
	for i := range rows {
		rows[i] = query.BankAccountView{ID: uuid.NewString(), CreatedAt: at.Add(-time.Duration(i) * time.Hour)}
	}
	return rows, nil
}

// LF-SB-2: every list binds its cursors to its key and the caller's tenant, so one of another tenant or another list is 400 invalid_cursor.
func TestHandleListBankAccounts_RefusesACursorOfAnotherTenantOrList(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := app.Application{Queries: app.Queries{ListBankAccounts: query.NewListBankAccountsHandler(noAccounts{})}}
	tid := uuid.NewString()
	get := func(cursor string) *httptest.ResponseRecorder {
		ctx := tenancy.WithID(t.Context(), tenancy.ID(tid))
		rec := httptest.NewRecorder()
		handleListBankAccounts(log, a).ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/?page_size=1&cursor="+url.QueryEscape(cursor), http.NoBody))
		return rec
	}
	bindtest.ForTenant(t, pagination.ListCompanySettingsBankAccounts, tid,
		func(t *testing.T) string { return bindtest.NextCursor(t, get("")) },
		func(t *testing.T, b pagination.Binding) string {
			token, err := pagination.Encode(pagination.Cursor{SortValue: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC), ID: uuid.NewString()}, b)
			require.NoError(t, err)
			return token
		},
		get)
}
