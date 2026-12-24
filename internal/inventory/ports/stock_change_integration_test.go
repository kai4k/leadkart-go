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

// A write-off or adjustment moves stock only when a second member approves it; the queue,
// own list, rejection and withdrawal work over HTTP and through the real table.
func TestHTTP_Inventory_StockChangeNeedsASecondPerson(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "stockchange").AccessToken
	p := hosttest.InvCreateProduct(t, f, tok, "CHG-1", nil)
	batch := hosttest.InvBatchWithStock(t, f, tok, p, "B1", time.Now().UTC().AddDate(1, 0, 0), "inbound", 10)
	m := f.CreateMember(t, hosttest.RegisteredTenant{AccessToken: tok}, "accounts")
	f.AssignRole(t, tok, m.MembershipID, f.RoleIDByName(t, tok, role.SystemRoles.Tenant.AccountsManager))
	second := f.LoginToken(t, m.Email, m.Password)

	const path = "/api/v1/inventory/adjustment-requests"
	ask := func() string {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodPost, path, tok, map[string]any{"batch_id": batch, "type": "adjustment", "direction": "down", "quantity": 4, "reason": "count"})
		if r.Status != http.StatusCreated {
			t.Fatalf("request: %d %s", r.Status, r.Body)
		}
		id, _ := hosttest.InvObj(t, r.Body)["id"].(string)
		return id
	}
	decide := func(token, id, verb string, body map[string]any, status int, state string) {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodPost, path+"/"+id+"/"+verb, token, body)
		if r.Status != status {
			t.Fatalf("%s: %d %s, want %d", verb, r.Status, r.Body, status)
		}
		if state != "" {
			hosttest.InvWant(t, hosttest.InvObj(t, r.Body), "state", state)
		}
	}
	listed := func(token, query string) int {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, path+query, token, nil)
		if r.Status != http.StatusOK {
			t.Fatalf("list %s: %d %s", query, r.Status, r.Body)
		}
		items, _ := hosttest.InvObj(t, r.Body)["items"].([]any)
		return len(items)
	}

	id := ask()
	if onHand, _ := hosttest.InvBatchState(t, f, tok, batch); onHand != 10 {
		t.Fatalf("on hand %v after only asking, want 10", onHand)
	}
	if listed(second, "?box=to_decide") != 1 || listed(second, "") != 0 || listed(tok, "") != 1 {
		t.Fatal("the request must be in the approver's queue and the requester's own list only")
	}
	decide(tok, id, "approve", nil, http.StatusForbidden, "")
	decide(second, id, "approve", nil, http.StatusOK, "approved")
	decide(second, id, "approve", nil, http.StatusConflict, "")
	if onHand, _ := hosttest.InvBatchState(t, f, tok, batch); onHand != 6 {
		t.Fatalf("on hand %v after approval, want 6", onHand)
	}
	decide(second, ask(), "reject", map[string]any{"reason": "recount first"}, http.StatusOK, "rejected")
	decide(tok, ask(), "cancel", nil, http.StatusOK, "withdrawn")
	if got := listed(tok, "?state=pending"); got != 0 {
		t.Errorf("%d pending left, want 0", got)
	}
}
