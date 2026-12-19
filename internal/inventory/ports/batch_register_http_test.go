package ports

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
)

func parseRegister(t *testing.T, rawQuery string) (query.ListBatchRegisterQuery, *httptest.ResponseRecorder, bool) {
	t.Helper()
	rec := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/?"+rawQuery, http.NoBody)
	lq, ok := parseBatchRegisterQuery(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), r, tenant.ID(uuid.NewString()))
	return lq, rec, ok
}

func TestParseBatchRegisterQuery_ReadsEveryFilter(t *testing.T) {
	t.Parallel()
	productID := uuid.NewString()

	lq, rec, ok := parseRegister(t, "sort=quantity:desc&status=quarantined&has_stock=true&maker=%20AcMe&q=Lot-1&expiring_within_days=30"+
		"&expiry_from=2027-01-01&expiry_to=2027-12-31&page_size=10&product_id="+productID)

	require.True(t, ok, rec.Body.String())
	assert.Equal(t, "quantity:desc", lq.Sort.String())
	assert.Equal(t, query.RegisterStatusQuarantined, lq.Status)
	assert.True(t, lq.HasStock)
	assert.Equal(t, "acme", lq.Maker)
	assert.Equal(t, "lot-1", lq.NumberPrefix)
	assert.Equal(t, productID, lq.ProductID)
	assert.Equal(t, 10, lq.PageSize)
	require.NotNil(t, lq.ExpiringWithinDays)
	assert.Equal(t, 30, *lq.ExpiringWithinDays)
	require.NotNil(t, lq.ExpiryFrom)
	assert.Equal(t, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), lq.ExpiryFrom.UTC())
	require.NotNil(t, lq.ExpiryTo)
}

func TestParseBatchRegisterQuery_DefaultsToSoonestExpiry(t *testing.T) {
	t.Parallel()

	lq, rec, ok := parseRegister(t, "")

	require.True(t, ok, rec.Body.String())
	assert.Equal(t, "expiry:asc", lq.Sort.String())
	assert.Empty(t, lq.Status)
	assert.Nil(t, lq.ExpiringWithinDays)
}

func TestParseBatchRegisterQuery_Refuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, rawQuery, code string }{
		{"an unknown sort", "sort=name:asc", "invalid_sort"},
		{"an unknown status", "status=sold", "invalid_filter"},
		{"two statuses", "status=expired&status=sellable", "invalid_filter"},
		{"a negative horizon", "expiring_within_days=-1", "invalid_filter"},
		{"a horizon that is no number", "expiring_within_days=soon", "invalid_filter"},
		{"a bad date", "expiry_from=tomorrow", "invalid_expiry_from"},
		{"a cursor of nowhere", "cursor=nonsense", "invalid_cursor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, rec, ok := parseRegister(t, tc.rawQuery)

			assert.False(t, ok)
			assert.Equal(t, http.StatusBadRequest, rec.Code)
			assert.Contains(t, rec.Body.String(), tc.code)
		})
	}
}
