//go:build integration

// arch-test:no-timeout-needed — newE2EFixtureAt → startWiredPostgresForHTTP uses context.WithTimeout(90s) internally; waitFor bounds every wait.

package main

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/pg"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// stockAnswerPools are the pools a running test stack hears Inventory's "held" answer on (startFulfilmentStackWith
// records them).
var stockAnswerPools sync.Map

// ensureStockHeld brings a confirmed order to where it can be packed: with a stack running on the fixture's pool it
// waits for Inventory's answer, without one it records the answer itself.
func ensureStockHeld(t *testing.T, f e2eFixture, tok, orderPath string) {
	t.Helper()
	tid := tenantOfToken(t, tok)
	o := tokenOrder{f: f, owner: registeredTenant{TenantID: tid}, orderID: strings.TrimPrefix(orderPath, "/api/v1/orders/orders/")}
	if _, running := stockAnswerPools.Load(f.Pool); running {
		waitFor(t, "the order hears its stock is held", func() bool { return o.stored(t).StockState() == order.StockHeld })
		return
	}
	recordStockHeld(t, f, tok, orderPath)
}

// recordStockHeld writes the "held" answer on the order itself, whatever Inventory holds.
func recordStockHeld(t *testing.T, f e2eFixture, tok, orderPath string) {
	t.Helper()
	tid, orderID := tenantOfToken(t, tok), strings.TrimPrefix(orderPath, "/api/v1/orders/orders/")
	repo := ordersadapters.NewOrderRepository(f.Pool, pg.NewTransactor(f.Pool))
	if err := repo.UpdateByID(tenancy.WithID(t.Context(), tenancy.ID(tid)), tenant.ID(tid), order.ID(orderID), func(stored *order.Order) (bool, error) {
		ordertest.Held(stored, time.Now())
		return true, nil
	}); err != nil {
		t.Fatalf("record the held stock: %v", err)
	}
}

// shortOrder confirms an order of 10 units of a product that has no stock, and waits until the order hears it.
func shortOrder(t *testing.T, f e2eFixture, tok, sku string) (productID, orderPath string, o tokenOrder) {
	t.Helper()
	productID = invCreateProduct(t, f, tok, sku, map[string]any{"default_sale_rate_paise": 9000})
	orderID, orderPath := confirmedOrderOn(t, f, tok, productID, sku)
	o = tokenOrder{f: f, owner: registeredTenant{TenantID: tenantOfToken(t, tok)}, orderID: orderID, path: orderPath}
	waitFor(t, "the order hears its stock is short", func() bool { return o.stored(t).StockState() == order.StockShort })
	return productID, orderPath, o
}

func goodsIn(t *testing.T, f e2eFixture, tok, productID string) {
	t.Helper()
	now := time.Now().UTC()
	add := invAddBatch(t, f, tok, productID, "LOT-IN", expiry.MonthEnd(now.Year(), now.Month()+6), map[string]any{"initial_quantity": 20})
	if add.status != http.StatusCreated {
		t.Fatalf("add batch: %d %s", add.status, add.body)
	}
}

var shortPackBody = ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 100}

func TestE2E_PackShortOrderIs409(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tok := f.registerAndLogin(t, "packshort").AccessToken
	startFulfilmentStack(t, f.Pool)
	_, orderPath, _ := shortOrder(t, f, tok, "SHORT-PACK")

	r := f.authedJSON(t, http.MethodPost, orderPath+"/pack", tok, shortPackBody)
	if r.status != http.StatusConflict || !strings.Contains(string(r.body), `"order_stock_not_held"`) {
		t.Fatalf("pack a short order: %d %s; want 409 order_stock_not_held", r.status, r.body)
	}
	if got := ordersState(t, f, tok, orderPath); got != "confirmed" {
		t.Fatalf("the refused order is %q, want confirmed", got)
	}
}

func TestE2E_ShortOrderRetriedAfterGoodsIn(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tok := f.registerAndLogin(t, "shortretry").AccessToken
	startFulfilmentStack(t, f.Pool)
	productID, orderPath, _ := shortOrder(t, f, tok, "SHORT-RETRY")

	goodsIn(t, f, tok, productID)
	if r := f.authedJSON(t, http.MethodPost, orderPath+"/stock-reservations", tok, nil); r.status != http.StatusOK {
		t.Fatalf("ask again: %d %s", r.status, r.body)
	}
	ensureStockHeld(t, f, tok, orderPath)
	again := f.authedJSON(t, http.MethodPost, orderPath+"/stock-reservations", tok, nil)
	if again.status != http.StatusConflict || !strings.Contains(string(again.body), `"order_stock_not_short"`) {
		t.Fatalf("ask again for held stock: %d %s; want 409 order_stock_not_short", again.status, again.body)
	}
	if r := f.authedJSON(t, http.MethodPost, orderPath+"/pack", tok, shortPackBody); r.status != http.StatusOK {
		t.Fatalf("pack: %d %s", r.status, r.body)
	}
	waitFor(t, "the packed order is invoiced", func() bool { return ordersState(t, f, tok, orderPath) == "invoiced" })
}

func TestE2E_StockReservationRetry_ReplaysOnce(t *testing.T) {
	t.Parallel()
	f, _ := newE2EChainFixture(t, nil)
	tok := f.registerAndLogin(t, "retryreplay").AccessToken
	startFulfilmentStack(t, f.Pool)
	_, orderPath, o := shortOrder(t, f, tok, "SHORT-REPLAY")

	send := func(commandID string) httpResp {
		t.Helper()
		return f.doWithHeaders(t, http.MethodPost, orderPath+"/stock-reservations", tok, nil,
			map[string]string{"X-Forwarded-For": "198.51.100.78", "X-Command-Id": commandID})
	}
	id := uuid.NewString()
	first := send(id)
	if first.status != http.StatusOK || first.header.Get("X-Idempotent-Replay") != "" {
		t.Fatalf("ask again: %d %s", first.status, first.body)
	}
	request := o.stored(t).ReservationRequestID()
	replay := send(id)
	if replay.status != http.StatusOK || replay.header.Get("X-Idempotent-Replay") != "true" || string(replay.body) != string(first.body) {
		t.Fatalf("replay: %d replay=%q %s; want the first answer", replay.status, replay.header.Get("X-Idempotent-Replay"), replay.body)
	}
	if got := o.stored(t).ReservationRequestID(); got != request {
		t.Fatalf("the replay asked again: request %q, then %q", request, got)
	}
}
