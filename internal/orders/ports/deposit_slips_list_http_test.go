package ports

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app"
)

// A list query this package cannot read is a 400 with its code, before the handler runs (the empty app is never reached).
func TestParseDepositSlipAndReceiptLists_Refusals(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Orders
	perms := []string{p.Cheques.Reconcile, p.Payments.Read, p.Orders.Read, p.Orders.ReadAll}
	for target, code := range map[string]string{
		"deposit-slips?sort=amount:desc":                        "invalid_sort",
		"deposit-slips?state=void":                              "invalid_filter",
		"deposit-slips?bank_account=x":                          "invalid_filter",
		"deposit-slips?number=abc":                              "invalid_filter",
		"deposit-slips?date_from=yesterday":                     "invalid_date_from",
		"deposit-slips?date_from=2026-02-02&date_to=2026-01-01": "invalid_date_range",
		"receipts?sort=number:asc":                              "invalid_sort",
		"receipts?cursor=junk":                                  "invalid_cursor",
		"receipts?status=paid":                                  "invalid_filter",
		"receipts?q=a":                                          "search_query_too_short",
	} {
		rec := routedAs(t, app.Application{}, tenancy.ID(uuid.NewString()), perms, http.MethodGet, "/api/v1/orders/"+target, "")
		require.Equal(t, http.StatusBadRequest, rec.Code, "%s: %s", target, rec.Body)
		var body map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		require.Equal(t, code, body["error"], target)
	}
}
