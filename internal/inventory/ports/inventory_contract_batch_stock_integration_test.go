//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package ports_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	expiryPkg "github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

// TestHTTP_Inventory_AddBatchWithInitialStock is audit finding C6: a batch and
// its first stock are written together or not at all.
func TestHTTP_Inventory_AddBatchWithInitialStock(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "invinit").AccessToken
	productID := hosttest.InvCreateProduct(t, f, tok, "INIT-1", nil)
	live := time.Now().UTC().AddDate(1, 0, 0)

	// With stock: one batch, one inbound ledger row, in one call.
	resp := hosttest.InvAddBatch(t, f, tok, productID, "WITH-STOCK", live, map[string]any{"initial_quantity": 25})
	if resp.Status != http.StatusCreated {
		t.Fatalf("with stock: status %d body %s", resp.Status, resp.Body)
	}
	batchID, _ := hosttest.InvObj(t, resp.Body)["batch_id"].(string)
	onHand, moves := hosttest.InvBatchState(t, f, tok, batchID)
	if onHand != 25 || len(moves) != 1 {
		t.Fatalf("with stock: on hand %v, %d ledger rows; want 25 and 1", onHand, len(moves))
	}
	hosttest.InvWant(t, moves[0], "type", "inbound")
	hosttest.InvWant(t, moves[0], "quantity", 25)
	hosttest.InvWant(t, moves[0], "quantity_on_hand_after", 25)
	hosttest.InvWant(t, hosttest.InvGetProduct(t, f, tok, productID), "stock_on_hand", 25)

	// Without the field, and with 0: unchanged behaviour, an empty batch.
	for number, extra := range map[string]map[string]any{"NO-FIELD": nil, "ZERO": {"initial_quantity": 0}} {
		resp := hosttest.InvAddBatch(t, f, tok, productID, number, live, extra)
		if resp.Status != http.StatusCreated {
			t.Fatalf("%s: status %d body %s", number, resp.Status, resp.Body)
		}
		id, _ := hosttest.InvObj(t, resp.Body)["batch_id"].(string)
		if onHand, moves := hosttest.InvBatchState(t, f, tok, id); onHand != 0 || len(moves) != 0 {
			t.Fatalf("%s: on hand %v, %d ledger rows; want 0 and 0", number, onHand, len(moves))
		}
	}
	before := hosttest.InvBatchCount(t, f, tok, productID)

	// A negative quantity is refused by field; no batch is left behind.
	resp = hosttest.InvAddBatch(t, f, tok, productID, "NEGATIVE", live, map[string]any{"initial_quantity": -5})
	if resp.Status != http.StatusUnprocessableEntity || hosttest.ErrorCode(t, resp.Body) != "validation_failed" {
		t.Fatalf("negative: status %d body %s; want 422 validation_failed", resp.Status, resp.Body)
	}
	if got := hosttest.InvFieldCodes(t, resp.Body, "initial_quantity"); !slices.Equal(got, []string{"too_small"}) {
		t.Fatalf("negative: errors.initial_quantity = %v, want [too_small]", got)
	}

	// Stock cannot be received into an expired batch (the existing inbound rule):
	// the whole request is refused, so the batch does not half-exist.
	resp = hosttest.InvAddBatch(t, f, tok, productID, "EXPIRED", expiryPkg.MonthEnd(time.Now().UTC().Year(), time.Now().UTC().Month()-1), map[string]any{"initial_quantity": 5})
	if resp.Status != http.StatusConflict || hosttest.ErrorCode(t, resp.Body) != "batch_expired" {
		t.Fatalf("expired with stock: status %d body %s; want 409 batch_expired", resp.Status, resp.Body)
	}
	if after := hosttest.InvBatchCount(t, f, tok, productID); after != before {
		t.Fatalf("batches after two refused requests = %d, want %d (nothing written)", after, before)
	}
	// The refused numbers are still free.
	if resp := hosttest.InvAddBatch(t, f, tok, productID, "EXPIRED", live, map[string]any{"initial_quantity": 5}); resp.Status != http.StatusCreated {
		t.Fatalf("reusing a refused batch number: status %d body %s; want 201", resp.Status, resp.Body)
	}
}
