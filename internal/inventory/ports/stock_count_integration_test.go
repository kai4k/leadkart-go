//go:build integration

// HTTP tests on the real database; the per-test fixture boots with
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package ports_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// A count is entered, submitted and posted by a second member; stock moved after
// counting is flagged and kept, and only one count runs at a time.
func TestHTTP_Inventory_StockCount(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "stockcount").AccessToken
	p := hosttest.InvCreateProduct(t, f, tok, "CNT-1", nil)
	batch := hosttest.InvBatchWithStock(t, f, tok, p, "B1", time.Now().UTC().AddDate(1, 0, 0), "inbound", 10)
	m := f.CreateMember(t, hosttest.RegisteredTenant{AccessToken: tok}, "accounts")
	f.AssignRole(t, tok, m.MembershipID, f.RoleIDByName(t, tok, role.SystemRoles.Tenant.AccountsManager))
	second := f.LoginToken(t, m.Email, m.Password)

	const path = "/api/v1/inventory/stock-counts"
	call := func(method, token, url string, body any, status int) map[string]any {
		t.Helper()
		r := f.AuthedJSON(t, method, url, token, body)
		if r.Status != status {
			t.Fatalf("%s %s: %d %s, want %d", method, url, r.Status, r.Body, status)
		}
		return hosttest.InvObj(t, r.Body)
	}
	id, _ := call(http.MethodPost, tok, path, nil, http.StatusCreated)["id"].(string)
	call(http.MethodPost, tok, path, nil, http.StatusConflict)
	one := path + "/" + id

	call(http.MethodPut, tok, one+"/lines", map[string]any{"lines": []any{map[string]any{"batch_id": batch}}}, http.StatusUnprocessableEntity)
	call(http.MethodPut, tok, one+"/lines", map[string]any{"lines": []any{map[string]any{"batch_id": batch, "counted": 7}}}, http.StatusOK)
	hosttest.InvMove(t, f, tok, batch, "inbound", 5)

	got := call(http.MethodGet, tok, one, nil, http.StatusOK)
	lines, _ := got["lines"].([]any)
	if len(lines) != 1 {
		t.Fatalf("lines: %v", got["lines"])
	}
	line, _ := lines[0].(map[string]any)
	for key, want := range map[string]any{"system_qty": 10.0, "counted": 7.0, "difference": -3.0, "on_hand": 15.0, "moved": true} {
		hosttest.InvWant(t, line, key, want)
	}

	hosttest.InvWant(t, call(http.MethodPost, tok, one+"/submissions", nil, http.StatusOK), "state", "submitted")
	call(http.MethodPost, tok, one+"/approve", nil, http.StatusForbidden)
	hosttest.InvWant(t, call(http.MethodPost, second, one+"/reject", map[string]any{"reason": "check again"}, http.StatusOK), "state", "open")
	call(http.MethodPost, tok, one+"/submissions", nil, http.StatusOK)
	hosttest.InvWant(t, call(http.MethodPost, second, one+"/approve", nil, http.StatusOK), "state", "posted")
	call(http.MethodPost, second, one+"/approve", nil, http.StatusConflict)
	if onHand, _ := hosttest.InvBatchState(t, f, tok, batch); onHand != 12 {
		t.Fatalf("on hand %v after posting, want 12", onHand)
	}

	next, _ := call(http.MethodPost, tok, path, nil, http.StatusCreated)["id"].(string)
	hosttest.InvWant(t, call(http.MethodPost, tok, path+"/"+next+"/cancel", nil, http.StatusOK), "state", "cancelled")
	if items, _ := call(http.MethodGet, tok, path+"?state=posted", nil, http.StatusOK)["items"].([]any); len(items) != 1 {
		t.Errorf("posted counts: %d, want 1", len(items))
	}
}
