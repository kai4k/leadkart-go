//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses context.WithTimeout(90s) internally;
// per-request HTTP uses t.Context() and every wait is bounded by waitFor.

// W1 sales rules: the confirmed order learns from Inventory's answer whether its stock is held or short.

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// quotedOrder is an approved order of quantity of a fresh product, and that product.
func quotedOrder(t *testing.T, f hosttest.HTTPFixture, name string, quantity int32) (hosttest.TokenOrder, string) {
	t.Helper()
	owner := f.RegisterAndLogin(t, name)
	productID := hosttest.InvCreateProduct(t, f, owner.AccessToken, "SS-"+uuid.NewString()[:8], map[string]any{"default_sale_rate_paise": 9000})
	q := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations", owner.AccessToken, ordersports.CreateQuotationRequest{
		CustomerLeadID: f.LeadFor(t, owner.AccessToken), Items: []ordersports.QuotationLineRequest{{ProductID: productID, Quantity: quantity}},
	})
	var quote ordersports.CreateQuotationResponse
	if q.Status != http.StatusCreated || json.Unmarshal(q.Body, &quote) != nil {
		t.Fatalf("create quotation: %d %s", q.Status, q.Body)
	}
	a := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+quote.QuotationID+"/approve", owner.AccessToken, nil)
	var approved ordersports.ApproveQuotationResponse
	if a.Status != http.StatusOK || json.Unmarshal(a.Body, &approved) != nil {
		t.Fatalf("approve: %d %s", a.Status, a.Body)
	}
	return hosttest.TokenOrder{F: f, Owner: owner, OrderID: approved.OrderID, Path: "/api/v1/orders/orders/" + approved.OrderID}, productID
}

func TestHTTP_ConfirmedOrderLearnsItsStockIsHeld(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	o, productID := quotedOrder(t, f, "stock-held", 4)
	hosttest.StartOrderEventStack(t, f.Pool)
	now := time.Now().UTC()
	add := hosttest.InvAddBatch(t, f, o.Owner.AccessToken, productID, "LOT-SS-1", expiry.MonthEnd(now.Year(), now.Month()+6), map[string]any{"initial_quantity": 20})
	if add.Status != http.StatusCreated {
		t.Fatalf("add batch: %d %s", add.Status, add.Body)
	}

	o.Post(t, "confirm", nil)

	hosttest.WaitFor(t, "the order learns its stock is held", func() bool { return o.Stored(t).StockState() == order.StockHeld })
}

func TestHTTP_ConfirmedOrderLearnsItIsShort(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	o, productID := quotedOrder(t, f, "stock-short", 4)
	hosttest.StartOrderEventStack(t, f.Pool)

	o.Post(t, "confirm", nil)

	hosttest.WaitFor(t, "the order learns it is short", func() bool { return o.Stored(t).StockState() == order.StockShort })
	want := order.Shortfall{ProductID: productID, RequestedQuantity: 4}
	if got := o.Stored(t).StockShortfalls(); len(got) != 1 || got[0] != want {
		t.Fatalf("shortfalls %+v, want %+v", got, want)
	}
}
