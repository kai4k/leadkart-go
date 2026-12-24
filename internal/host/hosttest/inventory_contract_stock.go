//go:build integration

package hosttest

import (
	"net/http"
	"testing"
	"time"

	expiryPkg "github.com/leadkart/leadkart-go/internal/common/expiry"
)

// invAddBatch adds a batch expiring on expiry; extra keys are merged into the body.
func InvAddBatch(t *testing.T, f HTTPFixture, tok, productID, number string, expiry time.Time, extra map[string]any) HttpResp {
	t.Helper()
	body := map[string]any{
		"batch_number":      number,
		"manufacture_date":  time.Now().UTC().AddDate(-2, 0, 0).Format(time.RFC3339),
		"expiry_month":      expiryPkg.PrintedMonth(expiry),
		"manufacturer_name": "Acme", "manufacturing_licence_number": "ML-1",
		"mrp_paise": 25000, "purchase_price_paise": 18000,
	}
	for k, v := range extra {
		body[k] = v
	}
	return f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/products/"+productID+"/batches", tok, body)
}

// invMovementBody is the movement-log body for a stock-adding test move: an adjustment says
// which way it goes (C-6), so these helpers put stock in ("up"); every other type carries none.
func InvMovementBody(moveType string, qty int, reason string) map[string]any {
	body := map[string]any{"type": moveType, "quantity": qty, "reason": reason}
	if moveType == "adjustment" {
		body["direction"] = "up"
	}
	return body
}
