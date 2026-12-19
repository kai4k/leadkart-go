package ports

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func parseBulkProducts(t *testing.T, body string) ([]string, *httptest.ResponseRecorder, bool) {
	t.Helper()
	rec := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(body))
	ids, ok := parseBulkProductIDs(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), r)
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = id.String()
	}
	return out, rec, ok
}

func TestParseBulkProductIDs_CountsEachMedicineOnce(t *testing.T) {
	t.Parallel()
	id := uuid.NewString()

	ids, rec, ok := parseBulkProducts(t, `{"product_ids":["`+id+`","`+strings.ToUpper(id)+`"]}`)

	require.True(t, ok, rec.Body.String())
	assert.Equal(t, []string{id}, ids)
}

func TestParseBulkProductIDs_Refuses(t *testing.T) {
	t.Parallel()
	many := make([]string, 201)
	for i := range many {
		many[i] = `"` + uuid.NewString() + `"`
	}
	for _, tc := range []struct{ name, body, code string }{
		{"no JSON", "{", "invalid_body"},
		{"nothing named", `{"product_ids":[]}`, "invalid_selection"},
		{"an id that is not a UUID", `{"product_ids":["nope"]}`, "invalid_id"},
		{"201 medicines", `{"product_ids":[` + strings.Join(many, ",") + `]}`, "too_many_products"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, rec, ok := parseBulkProducts(t, tc.body)

			assert.False(t, ok)
			assert.Equal(t, http.StatusBadRequest, rec.Code)
			assert.Contains(t, rec.Body.String(), tc.code)
		})
	}
}
