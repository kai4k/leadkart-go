//go:build integration

// arch-test:no-timeout-needed — newE2E*Fixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package main

import (
	"encoding/json"
	"net/http"
	"testing"

	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// TestE2E_Approvals_BulkApprove: the lead approves a selection holding one already decided; it is skipped, the
// others are approved with the note, and the same X-Command-Id answers the first answer again.
func TestE2E_Approvals_BulkApprove(t *testing.T) {
	t.Parallel()
	f, _ := newE2EChainFixture(t, nil) // the public chain, so X-Command-Id is honoured
	w := newApprovalsWorldOn(t, f)
	ask := func() string {
		r := w.f.authedJSON(t, http.MethodPost, w.quotes+"/"+w.quote(t, 800)+"/discount-approvals", w.repTok,
			ordersports.RequestDiscountApprovalRequest{Reason: "matching the distributor's rate"})
		var created ordersports.CreatedIDResponse
		if r.status != http.StatusCreated || json.Unmarshal(r.body, &created) != nil {
			t.Fatalf("ask: %d %s", r.status, r.body)
		}
		return created.ID
	}
	first, decided, second := ask(), ask(), ask()
	wantCode(t, "one is decided first", w.f.authedJSON(t, http.MethodPost, "/api/v1/orders/approvals/"+decided+"/approve", w.leadTok, nil), http.StatusOK, "")

	const path = "/api/v1/orders/approvals/bulk-approve"
	body := ordersports.BulkApproveRequest{ApprovalIDs: []string{first, decided, second}, Note: "quarter-end push"}
	hdr := map[string]string{"X-Command-Id": "0190f1e2-0000-7000-8000-0000000a8001"}
	wantCode(t, "nothing selected", w.f.authedJSON(t, http.MethodPost, path, w.otherTok, ordersports.BulkApproveRequest{}), http.StatusBadRequest, "invalid_selection")

	got := w.f.doWithHeaders(t, http.MethodPost, path, w.leadTok, body, hdr)
	var out ordersports.BulkApproveResponse
	if got.status != http.StatusOK || json.Unmarshal(got.body, &out) != nil {
		t.Fatalf("bulk approve: %d %s", got.status, got.body)
	}
	if out.Approved != 2 || len(out.Skipped) != 1 || out.Skipped[0].ApprovalID != decided || out.Skipped[0].Code != "not_pending" {
		t.Fatalf("answer %+v, want 2 approved and %s skipped not_pending", out, decided)
	}
	again := w.f.doWithHeaders(t, http.MethodPost, path, w.leadTok, body, hdr)
	if again.status != http.StatusOK || again.header.Get("X-Idempotent-Replay") != "true" || string(again.body) != string(got.body) {
		t.Fatalf("replay: %d %s, want the first answer %s", again.status, again.body, got.body)
	}

	r := w.f.authedJSON(t, http.MethodGet, "/api/v1/orders/approvals/"+second, w.leadTok, nil)
	var dto ordersports.ApprovalDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &dto) != nil || dto.State != "approved" || dto.DecisionReason != "quarter-end push" {
		t.Fatalf("after the bulk approve: %d %s, want approved with the note", r.status, r.body)
	}
}
