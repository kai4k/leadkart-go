package ports

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/inventory/app"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

// A correction of a blank field answers 422 field_not_set, keyed by the request member.
func TestCorrectionErrors_UnsetFieldIs422(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	rec := httptest.NewRecorder()
	writeCorrectBatchError(t.Context(), rec, log, &completeness.NotSetError{
		Kind: completeness.KindBatch, Fields: []string{batch.FieldExpiryDate, batch.FieldMRP},
	})
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	require.Contains(t, rec.Body.String(), `"error":"field_not_set"`)
	require.Contains(t, rec.Body.String(), `"expiry":["field_not_set"]`)
	require.Contains(t, rec.Body.String(), `"mrp_paise":["field_not_set"]`)

	rec = httptest.NewRecorder()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
	writeProductResult(rec, log, r, app.Application{}, "", "", "correct product",
		&completeness.NotSetError{Kind: completeness.KindProduct, Fields: []string{"pack_size"}})
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	require.Contains(t, rec.Body.String(), `"pack_size":["field_not_set"]`)
}
