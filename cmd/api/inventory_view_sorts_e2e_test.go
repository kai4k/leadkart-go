//go:build integration

// arch-test:no-timeout-needed — newE2EFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package main

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"

	expiryPkg "github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	inventorysubscribers "github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
)

// runStockFacts starts the forwarder and a router hosting the stock facts subscribers, bound as
// cmd/worker binds them.
func runStockFacts(t *testing.T, f e2eFixture) {
	t.Helper()
	tx := pg.NewTransactor(f.Pool)
	log := silentLogger()
	sub := inventorysubscribers.NewStockFactsSubscriber(
		inventorycommand.NewRecomputeStockFactsHandler(inventoryadapters.NewStockFacts(f.Pool, tx)))
	stack := policyStack{pool: f.Pool, tx: tx, pubsub: messaging.NewPubSub(watermill.NewSlogLogger(log))}
	t.Cleanup(func() { _ = stack.pubsub.Close() })
	stack.runRouter(t, inventorysubscribers.StockFactsHandlers(sub))
	forwarder, err := messaging.NewOutboxForwarder(f.Pool, stack.pubsub, watermill.NewSlogLogger(log))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() {
		if err := forwarder.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			t.Logf("forwarder: %v", err)
		}
	}()
	t.Cleanup(func() { _ = forwarder.Close() })
}

// The view sorts (W3 lists plan 5, L1): medicines by name, stock, expiry and value over HTTP, the
// stock orders following the event-fed facts.
func TestE2E_Inventory_ViewSorts(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tok := f.registerAndLogin(t, "viewsorts").AccessToken
	runStockFacts(t, f)
	now := time.Now().UTC()
	month := func(plus int) time.Time { return expiryPkg.MonthEnd(now.Year(), now.Month()+time.Month(plus)) }
	alpha := invCreateProduct(t, f, tok, "SORT-A", map[string]any{"name": "Alpha"})
	beta := invCreateProduct(t, f, tok, "SORT-B", map[string]any{"name": "beta"})
	gamma := invCreateProduct(t, f, tok, "SORT-C", map[string]any{"name": "Gamma"})
	invBatchWithStock(t, f, tok, alpha, "A-1", month(14), "inbound", 10)
	invBatchWithStock(t, f, tok, beta, "B-1", month(3), "inbound", 30)

	page := func(query string) (ids []string, body map[string]any) {
		t.Helper()
		resp := f.authedJSON(t, http.MethodGet, "/api/v1/inventory/products?"+query, tok, nil)
		if resp.status != http.StatusOK {
			t.Fatalf("GET ?%s: status %d body %s", query, resp.status, resp.body)
		}
		body = invObj(t, resp.body)
		items, _ := body["items"].([]any)
		for _, it := range items {
			m, _ := it.(map[string]any)
			id, _ := m["id"].(string)
			ids = append(ids, id)
		}
		return ids, body
	}
	// The stock orders are right only once the movements have been folded into the facts.
	waitFor(t, "the stock facts to follow the movements", func() bool {
		byStock, _ := page("sort=on_hand:desc")
		byValue, _ := page("sort=stock_value:desc")
		return slices.Equal(byStock, []string{beta, alpha, gamma}) && slices.Equal(byValue, []string{beta, alpha, gamma})
	})

	for sort, want := range map[string][]string{
		"name:asc":           {alpha, beta, gamma},
		"on_hand:desc":       {beta, alpha, gamma},
		"on_hand:asc":        {gamma, alpha, beta},
		"nearest_expiry:asc": {beta, alpha, gamma},
		"stock_value:desc":   {beta, alpha, gamma},
	} {
		var got []string
		cursor := ""
		for range len(want) + 1 {
			ids, body := page("page_size=1&sort=" + sort + cursor)
			invWant(t, body, "sort", sort)
			got = append(got, ids...)
			next, _ := body["next_cursor"].(string)
			if next == "" {
				break
			}
			cursor = "&cursor=" + next
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s page by page: ids %v, want %v", sort, got, want)
		}
	}

	_, body := page("page_size=1&sort=name:asc")
	cursor, _ := body["next_cursor"].(string)
	resp := f.authedJSON(t, http.MethodGet, "/api/v1/inventory/products?sort=on_hand:asc&cursor="+cursor, tok, nil)
	if resp.status != http.StatusBadRequest || errorCode(t, resp.body) != "invalid_cursor" {
		t.Fatalf("a cursor of another sort: status %d body %s; want 400 invalid_cursor", resp.status, resp.body)
	}
}
