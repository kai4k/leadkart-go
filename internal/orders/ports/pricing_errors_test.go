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

// GOR-I1, GOR-I2: a customer without a recorded state is 422 customer_state_missing on
// customer_lead_id; a company without a GSTIN is 422 company_gstin_missing. Neither is a bare 422
// validation_failed, and neither is answered as a supply within the state.
func TestMapPricing_TheSupplyStatesAreNamed(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err    error
		code   string
		fields map[string][]string
	}{
		"customer state": {fmt.Errorf("orders create_quotation: %w", quotation.ErrCustomerStateMissing), "customer_state_missing",
			map[string][]string{"customer_lead_id": {"customer_state_missing"}}},
		"company gstin": {fmt.Errorf("orders revise_quotation: %w", quotation.ErrCompanyGSTINMissing), "company_gstin_missing", nil},
	} {
		w := httptest.NewRecorder()
		require.True(t, mapPricing(w, tc.err), name)
		require.Equal(t, http.StatusUnprocessableEntity, w.Code, name)
		var body struct {
			Error  string              `json:"error"`
			Errors map[string][]string `json:"errors"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), name)
		require.Equal(t, tc.code, body.Error, name)
		require.Equal(t, tc.fields, body.Errors, name)
	}
}
