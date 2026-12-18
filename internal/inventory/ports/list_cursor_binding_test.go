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
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/app"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// movementsReader is a product whose ledger holds three movements.
type movementsReader struct{}

func (movementsReader) ProductExists(context.Context, tenant.ID, product.ID) (bool, error) {
	return true, nil
}

func (movementsReader) ListProductMovements(context.Context, tenant.ID, product.ID, batch.MovementType, pagination.Cursor, int) ([]query.ProductMovementView, error) {
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	rows := make([]query.ProductMovementView, 3)
	for i := range rows {
		rows[i] = query.ProductMovementView{MovementView: query.MovementView{ID: uuid.NewString(), OccurredAt: at.Add(-time.Duration(i) * time.Hour)}}
	}
	return rows, nil
}

// LF-SB-2: every list binds its cursors to its key and the caller's tenant, so one of another tenant or another list is 400 invalid_cursor.
func TestListProductMovements_RefusesACursorOfAnotherTenantOrList(t *testing.T) {
	t.Parallel()
	mine := uuid.NewString()
	a := app.Application{Queries: app.Queries{ListProductMovementsPage: query.NewListProductMovementsPageHandler(movementsReader{})}}
	h := handleListProductMovements(slog.New(slog.NewTextHandler(io.Discard, nil)), a)
	get := func(cursor string) *httptest.ResponseRecorder {
		ctx := tenancy.WithID(t.Context(), tenancy.ID(mine))
		r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/?page_size=1&cursor="+url.QueryEscape(cursor), http.NoBody)
		r.SetPathValue("productId", uuid.NewString())
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	bindtest.ForTenant(t, pagination.ListInventoryProductMoves, mine,
		func(t *testing.T) string { return bindtest.NextCursor(t, get("")) },
		func(t *testing.T, b pagination.Binding) string {
			token, err := pagination.Encode(pagination.Cursor{SortValue: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC), ID: uuid.NewString()}, b)
			require.NoError(t, err)
			return token
		},
		get)
}
