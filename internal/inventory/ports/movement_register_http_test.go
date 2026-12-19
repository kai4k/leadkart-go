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
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

func parseMovements(t *testing.T, rawQuery string) (query.ListMovementRegisterQuery, *httptest.ResponseRecorder, bool) {
	t.Helper()
	rec := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/?"+rawQuery, http.NoBody)
	lq, ok := parseMovementRegisterQuery(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), r, tenant.ID(uuid.NewString()))
	return lq, rec, ok
}

func TestParseMovementRegisterQuery_ReadsEveryFilter(t *testing.T) {
	t.Parallel()
	productID, batchID := uuid.NewString(), uuid.NewString()

	lq, rec, ok := parseMovements(t, "sort=occurred:asc&type=inbound&type=write_off&occurred_from=2026-12-01&occurred_to=2026-12-31"+
		"&page_size=10&product_id="+productID+"&batch_id="+batchID)

	require.True(t, ok, rec.Body.String())
	assert.Equal(t, "occurred:asc", lq.Sort.String())
	assert.Equal(t, []batch.MovementType{batch.MovementInbound, batch.MovementWriteOff}, lq.Types)
	assert.Equal(t, productID, lq.ProductID)
	assert.Equal(t, batchID, lq.BatchID)
	assert.Equal(t, 10, lq.PageSize)
	require.NotNil(t, lq.From)
	assert.Equal(t, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), lq.From.UTC())
	require.NotNil(t, lq.To)
	assert.Equal(t, time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC), lq.To.UTC())
}

func TestParseMovementRegisterQuery_DefaultsToNewestFirst(t *testing.T) {
	t.Parallel()

	lq, rec, ok := parseMovements(t, "")

	require.True(t, ok, rec.Body.String())
	assert.Equal(t, "occurred:desc", lq.Sort.String())
	assert.Empty(t, lq.Types)
	assert.Nil(t, lq.From)
}

func TestParseMovementRegisterQuery_Refuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, rawQuery, code string }{
		{"an unknown sort", "sort=quantity:desc", "invalid_sort"},
		{"an unknown type", "type=theft", "invalid_filter"},
		{"a bad date", "occurred_from=yesterday", "invalid_occurred_from"},
		{"a range backwards", "occurred_from=2026-12-02&occurred_to=2026-12-01", "invalid_occurred_range"},
		{"a medicine that is no id", "product_id=abc", "product_id"},
		{"a batch that is no id", "batch_id=abc", "batch_id"},
		{"a cursor of nowhere", "cursor=nonsense", "invalid_cursor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, rec, ok := parseMovements(t, tc.rawQuery)

			assert.False(t, ok)
			assert.Equal(t, http.StatusBadRequest, rec.Code)
			assert.Contains(t, rec.Body.String(), tc.code)
		})
	}
}
