//go:build integration

// arch-test:no-timeout-needed — newE2EFixtureAt → startWiredPostgresForHTTP uses context.WithTimeout(90s) internally;
// per-request HTTP uses t.Context() and every wait is bounded by waitFor.

// W1 sales rules: the confirmed order learns from Inventory's answer whether its stock is held or short.

package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// stored is the order as Orders keeps it.
func (o tokenOrder) stored(t *testing.T) *order.Order {
	t.Helper()
	repo := ordersadapters.NewOrderRepository(o.f.Pool, pg.NewTransactor(o.f.Pool))
	got, err := repo.GetByID(tenancy.WithID(t.Context(), tenancy.ID(o.owner.TenantID)), tenant.ID(o.owner.TenantID), order.ID(o.orderID))
	if err != nil {
		t.Fatalf("load the order: %v", err)
	}
	return got
}

// quotedOrder is an approved order of quantity of a fresh product, and that product.
func quotedOrder(t *testing.T, f e2eFixture, name string, quantity int32) (tokenOrder, string) {
	t.Helper()
	owner := f.registerAndLogin(t, name)
	productID := invCreateProduct(t, f, owner.AccessToken, "SS-"+uuid.NewString()[:8], map[string]any{"default_sale_rate_paise": 9000})
	q := f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations", owner.AccessToken, ordersports.CreateQuotationRequest{
		CustomerLeadID: f.leadFor(t, owner.AccessToken), Items: []ordersports.QuotationLineRequest{{ProductID: productID, Quantity: quantity}},
	})
	var quote ordersports.CreateQuotationResponse
	if q.status != http.StatusCreated || json.Unmarshal(q.body, &quote) != nil {
		t.Fatalf("create quotation: %d %s", q.status, q.body)
	}
	a := f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+quote.QuotationID+"/approve", owner.AccessToken, nil)
	var approved ordersports.ApproveQuotationResponse
	if a.status != http.StatusOK || json.Unmarshal(a.body, &approved) != nil {
		t.Fatalf("approve: %d %s", a.status, a.body)
	}
	return tokenOrder{f: f, owner: owner, orderID: approved.OrderID, path: "/api/v1/orders/orders/" + approved.OrderID}, productID
}

func TestE2E_ConfirmedOrderLearnsItsStockIsHeld(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	o, productID := quotedOrder(t, f, "stock-held", 4)
	startOrderEventStack(t, f.Pool)
	now := time.Now().UTC()
	add := invAddBatch(t, f, o.owner.AccessToken, productID, "LOT-SS-1", expiry.MonthEnd(now.Year(), now.Month()+6), map[string]any{"initial_quantity": 20})
	if add.status != http.StatusCreated {
		t.Fatalf("add batch: %d %s", add.status, add.body)
	}

	o.post(t, "confirm", nil)

	waitFor(t, "the order learns its stock is held", func() bool { return o.stored(t).StockState() == order.StockHeld })
}

func TestE2E_ConfirmedOrderLearnsItIsShort(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	o, productID := quotedOrder(t, f, "stock-short", 4)
	startOrderEventStack(t, f.Pool)

	o.post(t, "confirm", nil)

	waitFor(t, "the order learns it is short", func() bool { return o.stored(t).StockState() == order.StockShort })
	want := order.Shortfall{ProductID: productID, RequestedQuantity: 4}
	if got := o.stored(t).StockShortfalls(); len(got) != 1 || got[0] != want {
		t.Fatalf("shortfalls %+v, want %+v", got, want)
	}
}
