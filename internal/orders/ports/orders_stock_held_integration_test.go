//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses context.WithTimeout(90s) internally; waitFor bounds every wait.

package ports_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// shortOrder confirms an order of 10 units of a product that has no stock, and waits until the order hears it.
func shortOrder(t *testing.T, f hosttest.HTTPFixture, tok, sku string) (productID, orderPath string, o hosttest.TokenOrder) {
	t.Helper()
	productID = hosttest.InvCreateProduct(t, f, tok, sku, map[string]any{"default_sale_rate_paise": 9000})
	orderID, orderPath := hosttest.ConfirmedOrderOn(t, f, tok, productID, sku)
	o = hosttest.TokenOrder{F: f, Owner: hosttest.RegisteredTenant{TenantID: hosttest.TenantOfToken(t, tok)}, OrderID: orderID, Path: orderPath}
	hosttest.WaitFor(t, "the order hears its stock is short", func() bool { return o.Stored(t).StockState() == order.StockShort })
	return productID, orderPath, o
}

func goodsIn(t *testing.T, f hosttest.HTTPFixture, tok, productID string) {
	t.Helper()
	now := time.Now().UTC()
	add := hosttest.InvAddBatch(t, f, tok, productID, "LOT-IN", expiry.MonthEnd(now.Year(), now.Month()+6), map[string]any{"initial_quantity": 20})
	if add.Status != http.StatusCreated {
		t.Fatalf("add batch: %d %s", add.Status, add.Body)
	}
}

var shortPackBody = ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 100}

func TestHTTP_PackShortOrderIs409(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "packshort").AccessToken
	hosttest.StartFulfilmentStack(t, f.Pool)
	_, orderPath, _ := shortOrder(t, f, tok, "SHORT-PACK")

	r := f.AuthedJSON(t, http.MethodPost, orderPath+"/pack", tok, shortPackBody)
	if r.Status != http.StatusConflict || !strings.Contains(string(r.Body), `"order_stock_not_held"`) {
		t.Fatalf("pack a short order: %d %s; want 409 order_stock_not_held", r.Status, r.Body)
	}
	if got := hosttest.OrdersState(t, f, tok, orderPath); got != "confirmed" {
		t.Fatalf("the refused order is %q, want confirmed", got)
	}
}

func TestHTTP_ShortOrderRetriedAfterGoodsIn(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "shortretry").AccessToken
	hosttest.StartFulfilmentStack(t, f.Pool)
	productID, orderPath, _ := shortOrder(t, f, tok, "SHORT-RETRY")

	goodsIn(t, f, tok, productID)
	if r := f.AuthedJSON(t, http.MethodPost, orderPath+"/stock-reservations", tok, nil); r.Status != http.StatusOK {
		t.Fatalf("ask again: %d %s", r.Status, r.Body)
	}
	hosttest.EnsureStockHeld(t, f, tok, orderPath)
	again := f.AuthedJSON(t, http.MethodPost, orderPath+"/stock-reservations", tok, nil)
	if again.Status != http.StatusConflict || !strings.Contains(string(again.Body), `"order_stock_not_short"`) {
		t.Fatalf("ask again for held stock: %d %s; want 409 order_stock_not_short", again.Status, again.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, orderPath+"/pack", tok, shortPackBody); r.Status != http.StatusOK {
		t.Fatalf("pack: %d %s", r.Status, r.Body)
	}
	hosttest.WaitFor(t, "the packed order is invoiced", func() bool { return hosttest.OrdersState(t, f, tok, orderPath) == "invoiced" })
}

func TestHTTP_StockReservationRetry_ReplaysOnce(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixture(t, nil)
	tok := f.RegisterAndLogin(t, "retryreplay").AccessToken
	hosttest.StartFulfilmentStack(t, f.Pool)
	_, orderPath, o := shortOrder(t, f, tok, "SHORT-REPLAY")

	send := func(commandID string) hosttest.HttpResp {
		t.Helper()
		return f.DoWithHeaders(t, http.MethodPost, orderPath+"/stock-reservations", tok, nil,
			map[string]string{"X-Forwarded-For": "198.51.100.78", "X-Command-Id": commandID})
	}
	id := uuid.NewString()
	first := send(id)
	if first.Status != http.StatusOK || first.Header.Get("X-Idempotent-Replay") != "" {
		t.Fatalf("ask again: %d %s", first.Status, first.Body)
	}
	request := o.Stored(t).ReservationRequestID()
	replay := send(id)
	if replay.Status != http.StatusOK || replay.Header.Get("X-Idempotent-Replay") != "true" || string(replay.Body) != string(first.Body) {
		t.Fatalf("replay: %d replay=%q %s; want the first answer", replay.Status, replay.Header.Get("X-Idempotent-Replay"), replay.Body)
	}
	if got := o.Stored(t).ReservationRequestID(); got != request {
		t.Fatalf("the replay asked again: request %q, then %q", request, got)
	}
}
