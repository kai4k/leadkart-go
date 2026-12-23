//go:build integration

// arch-test:no-timeout-needed — newHTTP*Fixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// TestHTTP_Approvals_BulkApprove: the lead approves a selection holding one already decided; it is skipped, the
// others are approved with the note, and the same X-Command-Id answers the first answer again.
func TestHTTP_Approvals_BulkApprove(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixture(t, nil) // the public chain, so X-Command-Id is honoured
	w := hosttest.NewApprovalsWorldOn(t, f)
	ask := func() string {
		r := w.F.AuthedJSON(t, http.MethodPost, w.Quotes+"/"+w.Quote(t, 800)+"/discount-approvals", w.RepTok,
			ordersports.RequestDiscountApprovalRequest{Reason: "matching the distributor's rate"})
		var created ordersports.CreatedIDResponse
		if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &created) != nil {
			t.Fatalf("ask: %d %s", r.Status, r.Body)
		}
		return created.ID
	}
	first, decided, second := ask(), ask(), ask()
	hosttest.WantCode(t, "one is decided first", w.F.AuthedJSON(t, http.MethodPost, "/api/v1/orders/approvals/"+decided+"/approve", w.LeadTok, nil), http.StatusOK, "")

	const path = "/api/v1/orders/approvals/bulk-approve"
	body := ordersports.BulkApproveRequest{ApprovalIDs: []string{first, decided, second}, Note: "quarter-end push"}
	hdr := map[string]string{"X-Command-Id": "0190f1e2-0000-7000-8000-0000000a8001"}
	hosttest.WantCode(t, "nothing selected", w.F.AuthedJSON(t, http.MethodPost, path, w.OtherTok, ordersports.BulkApproveRequest{}), http.StatusBadRequest, "invalid_selection")

	got := w.F.DoWithHeaders(t, http.MethodPost, path, w.LeadTok, body, hdr)
	var out ordersports.BulkApproveResponse
	if got.Status != http.StatusOK || json.Unmarshal(got.Body, &out) != nil {
		t.Fatalf("bulk approve: %d %s", got.Status, got.Body)
	}
	if out.Approved != 2 || len(out.Skipped) != 1 || out.Skipped[0].ApprovalID != decided || out.Skipped[0].Code != "not_pending" {
		t.Fatalf("answer %+v, want 2 approved and %s skipped not_pending", out, decided)
	}
	again := w.F.DoWithHeaders(t, http.MethodPost, path, w.LeadTok, body, hdr)
	if again.Status != http.StatusOK || again.Header.Get("X-Idempotent-Replay") != "true" || string(again.Body) != string(got.Body) {
		t.Fatalf("replay: %d %s, want the first answer %s", again.Status, again.Body, got.Body)
	}

	r := w.F.AuthedJSON(t, http.MethodGet, "/api/v1/orders/approvals/"+second, w.LeadTok, nil)
	var dto ordersports.ApprovalDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &dto) != nil || dto.State != "approved" || dto.DecisionReason != "quarter-end push" {
		t.Fatalf("after the bulk approve: %d %s, want approved with the note", r.Status, r.Body)
	}
}
