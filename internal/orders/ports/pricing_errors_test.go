package ports

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// GSTR-1 needs an HSN on every taxable sale: a line whose product has none is 422 product_hsn_missing,
// and the errors extension names the line's product_id so the form can point at it.
func TestMapPricing_AProductWithoutAnHSNNamesItsLine(t *testing.T) {
	t.Parallel()
	w := httptest.NewRecorder()
	err := fmt.Errorf("create quotation: %w", &quotation.HSNMissingError{Line: 2, ProductID: "0190a000-0000-7000-8000-0000000000p3"})
	require.True(t, mapPricing(w, err))
	require.Equal(t, http.StatusUnprocessableEntity, w.Code)
	var body struct {
		Error  string              `json:"error"`
		Errors map[string][]string `json:"errors"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Equal(t, "product_hsn_missing", body.Error)
	require.Equal(t, map[string][]string{"items[2].product_id": {"product_hsn_missing"}}, body.Errors)
}
