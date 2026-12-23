//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package ports_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

// The expiry month, the stock buckets and the quarantine flow through the API:
// a batch stores the last day of its printed month, set-apart units are never
// available, a write-off is a state change that keeps the batch and its history.
func TestHTTP_Inventory_ExpiryMonthBucketsQuarantineAndWriteOff(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "invexpiry").AccessToken
	p := hosttest.InvCreateProduct(t, f, tok, "EXP-1", nil)
	now := time.Now().UTC()
	month := func(plus int) time.Time { return expiry.MonthEnd(now.Year(), now.Month()+time.Month(plus)) }

	// The label month is the contract: a malformed or missing one is a field error.
	for _, c := range []struct {
		month any
		code  string
	}{{"2027-13", "invalid_format"}, {"03/2027", "invalid_format"}, {"2027-03-31", "invalid_format"}, {"", "required"}} {
		r := f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/products/"+p+"/batches", tok, map[string]any{
			"batch_number": "BAD", "manufacture_date": now.AddDate(-1, 0, 0).Format(time.RFC3339), "expiry_month": c.month,
			"manufacturer_name": "Acme", "manufacturing_licence_number": "ML-1", "mrp_paise": 100, "purchase_price_paise": 50,
		})
		if r.Status != http.StatusUnprocessableEntity || !slices.Equal(hosttest.InvFieldCodes(t, r.Body, "expiry_month"), []string{c.code}) {
			t.Fatalf("expiry_month %v: %d %s, want 422 expiry_month [%s]", c.month, r.Status, r.Body, c.code)
		}
	}
	// A batch cannot have been made tomorrow.
	r := hosttest.InvAddBatch(t, f, tok, p, "FUTURE", month(12), map[string]any{"manufacture_date": now.AddDate(0, 0, 3).Format(time.RFC3339)})
	if r.Status != http.StatusUnprocessableEntity || !slices.Equal(hosttest.InvFieldCodes(t, r.Body, "manufacture_date"), []string{"in_future"}) {
		t.Fatalf("future manufacture date: %d %s", r.Status, r.Body)
	}

	// A sellable batch with opening stock: the month and its last day, no warning.
	add := hosttest.InvAddBatch(t, f, tok, p, "SELL", month(6), map[string]any{"initial_quantity": 10})
	if add.Status != http.StatusCreated {
		t.Fatalf("add: %d %s", add.Status, add.Body)
	}
	body := hosttest.InvObj(t, add.Body)
	if w, _ := body["warnings"].([]any); len(w) != 0 {
		t.Fatalf("a sellable batch warned: %v", w)
	}
	id, _ := body["batch_id"].(string)
	b := hosttest.InvObj(t, f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+id, tok, nil).Body)
	hosttest.InvWant(t, b, "expiry_month", expiry.PrintedMonth(month(6)))
	hosttest.InvWant(t, b, "expiry_date", month(6).Format("2006-01-02")+"T00:00:00Z")
	hosttest.InvWant(t, b, "sellable", true)
	hosttest.InvWant(t, b, "past_printed_expiry", false)
	hosttest.InvWant(t, b, "quantity_available", 10)

	// Quarantine 4: set apart, never available, still on hand.
	if q := hosttest.InvMove(t, f, tok, id, "quarantine", 4); q.Status != http.StatusCreated {
		t.Fatalf("quarantine: %d %s", q.Status, q.Body)
	} else {
		hosttest.InvWant(t, hosttest.InvObj(t, q.Body), "quantity_quarantined_after", 4)
	}
	pr := hosttest.InvGetProduct(t, f, tok, p)
	hosttest.InvWant(t, pr, "stock_on_hand", 10)
	hosttest.InvWant(t, pr, "stock_available", 6)
	hosttest.InvWant(t, pr, "stock_quarantined", 4)
	if r := hosttest.InvMove(t, f, tok, id, "outbound", 7); r.Status != http.StatusConflict || hosttest.ErrorCode(t, r.Body) != "insufficient_stock" {
		t.Fatalf("shipping quarantined units: %d %s", r.Status, r.Body)
	}
	if r := hosttest.InvMove(t, f, tok, id, "quarantine", 7); r.Status != http.StatusConflict {
		t.Fatalf("quarantining more than the free units: %d %s", r.Status, r.Body)
	}

	// Write-off: a state change; the batch and its history stay.
	if r := hosttest.InvMove(t, f, tok, id, "write_off", 5); r.Status != http.StatusConflict || hosttest.ErrorCode(t, r.Body) != "insufficient_quarantined" {
		t.Fatalf("writing off more than is set apart: %d %s", r.Status, r.Body)
	}
	if r := hosttest.InvMove(t, f, tok, id, "write_off", 4); r.Status != http.StatusCreated {
		t.Fatalf("write-off: %d %s", r.Status, r.Body)
	}
	b = hosttest.InvObj(t, f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+id, tok, nil).Body)
	hosttest.InvWant(t, b, "quantity_on_hand", 6)
	hosttest.InvWant(t, b, "quantity_quarantined", 0)
	moves := hosttest.InvObj(t, f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+id+"/movements", tok, nil).Body)["items"].([]any)
	var kinds []string
	for _, m := range moves {
		kinds = append(kinds, m.(map[string]any)["type"].(string))
	}
	for _, want := range []string{"inbound", "quarantine", "write_off"} {
		if !slices.Contains(kinds, want) {
			t.Fatalf("ledger types %v: missing %s (history is kept)", kinds, want)
		}
	}

	// Stock received into a batch past the company cut-off (this printed month, default
	// stop: start of the printed month) is accepted with a warning and counts as unsellable.
	late := hosttest.InvAddBatch(t, f, tok, p, "LATE", month(0), map[string]any{"initial_quantity": 3})
	if late.Status != http.StatusCreated {
		t.Fatalf("past the cut-off: %d %s", late.Status, late.Body)
	}
	if w, _ := hosttest.InvObj(t, late.Body)["warnings"].([]any); len(w) != 1 || w[0] != "past_sellable_cutoff" {
		t.Fatalf("warnings = %v, want [past_sellable_cutoff]", w)
	}
	pr = hosttest.InvGetProduct(t, f, tok, p)
	hosttest.InvWant(t, pr, "stock_unsellable", 3)
	hosttest.InvWant(t, pr, "stock_available", 6)
}

// Review B3: stock past its printed expiry cannot leave as an outbound; it is set apart,
// then returned to the maker or written off. Each step is a ledger row; nothing is deleted.
func TestHTTP_Inventory_ExpiredStockCanOnlyBeSetApartReturnedOrWrittenOff(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "invexpdispose").AccessToken
	p := hosttest.InvCreateProduct(t, f, tok, "EXP-DISP", nil)
	now := time.Now().UTC()
	old := hosttest.InvAddBatch(t, f, tok, p, "OLD", expiry.MonthEnd(now.Year(), now.Month()-1), nil)
	id, _ := hosttest.InvObj(t, old.Body)["batch_id"].(string)
	if r := hosttest.InvMove(t, f, tok, id, "adjustment", 10); r.Status != http.StatusCreated {
		t.Fatalf("count correction: %d %s", r.Status, r.Body)
	}

	if r := hosttest.InvMove(t, f, tok, id, "outbound", 3); r.Status != http.StatusConflict || hosttest.ErrorCode(t, r.Body) != "batch_expired" {
		t.Fatalf("an outbound past the printed expiry: %d %s, want 409 batch_expired", r.Status, r.Body)
	}
	if r := hosttest.InvMove(t, f, tok, id, "quarantine", 10); r.Status != http.StatusCreated {
		t.Fatalf("setting expired stock apart: %d %s", r.Status, r.Body)
	}
	if r := hosttest.InvMove(t, f, tok, id, "release_quarantine", 1); r.Status != http.StatusConflict || hosttest.ErrorCode(t, r.Body) != "batch_expired" {
		t.Fatalf("releasing expired stock: %d %s", r.Status, r.Body)
	}
	if r := hosttest.InvMove(t, f, tok, id, "return_to_maker", 6); r.Status != http.StatusCreated {
		t.Fatalf("return to the maker: %d %s", r.Status, r.Body)
	}
	if r := hosttest.InvMove(t, f, tok, id, "return_to_maker", 5); r.Status != http.StatusConflict || hosttest.ErrorCode(t, r.Body) != "insufficient_quarantined" {
		t.Fatalf("returning more than is set apart: %d %s", r.Status, r.Body)
	}
	if r := hosttest.InvMove(t, f, tok, id, "write_off", 4); r.Status != http.StatusCreated {
		t.Fatalf("write-off: %d %s", r.Status, r.Body)
	}
	b := hosttest.InvObj(t, f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+id, tok, nil).Body)
	hosttest.InvWant(t, b, "quantity_on_hand", 0)
	hosttest.InvWant(t, b, "quantity_quarantined", 0)
	moves := hosttest.InvObj(t, f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+id+"/movements", tok, nil).Body)["items"].([]any)
	var kinds []string
	for _, m := range moves {
		kinds = append(kinds, m.(map[string]any)["type"].(string))
	}
	for _, want := range []string{"adjustment", "quarantine", "return_to_maker", "write_off"} {
		if !slices.Contains(kinds, want) {
			t.Fatalf("ledger types %v: missing %s (every step is a kept row)", kinds, want)
		}
	}
}

// Review S4: the retired gst_rate_bps is refused, not silently ignored with a success.
func TestHTTP_Inventory_RetiredFieldsAreRefusedNotIgnored(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "invretired").AccessToken
	p := hosttest.InvCreateProduct(t, f, tok, "RET-1", nil)
	for name, r := range map[string]hosttest.HttpResp{
		"patch gst_rate_bps":     f.AuthedJSON(t, http.MethodPatch, "/api/v1/inventory/products/"+p, tok, map[string]any{"gst_rate_bps": 500}),
		"create gst_rate_bps":    f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/products", tok, hosttest.InvProductBody("RET-2", map[string]any{"gst_rate_bps": 500})),
		"batch with expiry_date": f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/products/"+p+"/batches", tok, map[string]any{"batch_number": "X", "expiry_date": "2027-03-31T00:00:00Z"}),
	} {
		if r.Status != http.StatusBadRequest || hosttest.ErrorCode(t, r.Body) != "invalid_body" {
			t.Errorf("%s: %d %s, want 400 invalid_body", name, r.Status, r.Body)
		}
	}
}
