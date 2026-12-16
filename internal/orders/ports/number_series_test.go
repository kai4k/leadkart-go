package ports

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
)

// Review I1: a series with no number left this financial year that fits 16 characters is a typed
// 409 number_series_full on the invoice and credit-note routes (RFC 9457), never a 500.
func TestWriteSeriesFull(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	full := fmt.Errorf("orders invoice_order: allocate number: %w", fmt.Errorf("%w: TAX1/26-27/100000", invoicenumber.ErrSeriesFull))

	require.True(t, writeSeriesFull(rec, full))
	require.Equal(t, http.StatusConflict, rec.Code)
	var body struct {
		Error  string `json:"error"`
		Status int    `json:"status"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "number_series_full", body.Error)
	require.Equal(t, http.StatusConflict, body.Status)

	other := httptest.NewRecorder()
	require.False(t, writeSeriesFull(other, errors.New("boom")))
	require.Equal(t, 0, other.Body.Len(), "another error is left to the caller")
}
