//go:build integration

package hosttest

import (
	"maps"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	csports "github.com/leadkart/leadkart-go/internal/companysettings/ports"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
)

func InvMove(t *testing.T, f HTTPFixture, tok, batchID, kind string, qty int) HttpResp {
	t.Helper()
	return InvMoveBody(t, f, tok, batchID, InvMovementBody(kind, qty, "http "+kind))
}

// InvMoveBody logs a movement. Quarantine and its release are direct; the rest need two people, so tok
// asks and a new Accounts Manager approves; success answers 201 like a direct movement, else the refusing response.
func InvMoveBody(t *testing.T, f HTTPFixture, tok, batchID string, body map[string]any) HttpResp {
	t.Helper()
	if body["type"] == "quarantine" || body["type"] == "release_quarantine" {
		return f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/batches/"+batchID+"/movements", tok, body)
	}
	body = maps.Clone(body)
	body["batch_id"] = batchID
	asked := f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/adjustment-requests", tok, body)
	if asked.Status != http.StatusCreated {
		return asked
	}
	m := f.CreateMember(t, RegisteredTenant{AccessToken: tok}, "stockapprover")
	f.AssignRole(t, tok, m.MembershipID, f.RoleIDByName(t, tok, role.SystemRoles.Tenant.AccountsManager))
	id, _ := InvObj(t, asked.Body)["id"].(string)
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/adjustment-requests/"+id+"/approve",
		f.LoginToken(t, m.Email, m.Password), nil)
	if r.Status == http.StatusOK {
		r.Status = http.StatusCreated
	}
	return r
}

// httpRate adds a rate to the company GST list (the company confirms it by name) and
// returns its id: a product takes its rate ONLY from that list.
func HTTPRate(t *testing.T, f HTTPFixture, tok string, bps int) string {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodPost, CsRates, tok, map[string]any{
		"rate_bps": bps, "label": "GST " + time.Now().Format("150405.000000") + "-" + strconv.Itoa(bps), "confirmed_by": "A. Mehta (CA)",
		"confirmed_on": "2026-10-30", "reason": "http fixture",
	})
	if r.Status != http.StatusCreated {
		t.Fatalf("add gst rate %d: %d %s", bps, r.Status, r.Body)
	}
	id, _ := InvObj(t, r.Body)["id"].(string)
	SyncInventoryReplica(t, f, tok)
	return id
}

// syncInventoryReplica stores the company current policy version in the Inventory
// replica, as the policy-changed subscriber does in production.
func SyncInventoryReplica(t *testing.T, f HTTPFixture, tok string) {
	t.Helper()
	// In production the event stream (forwarder, router) carries the new policy version
	// to the Inventory replica, which the product handlers read; the http fixtures run
	// without that stream (it is proven in company_settings_replicas_http_test), so the
	// helper stores the current version in the replica as the subscriber would.
	cur := CsDecode[csports.SettingsDto](t, f.AuthedJSON(t, http.MethodGet, CsSettings, tok, nil), http.StatusOK)
	replica := inventoryadapters.NewPolicyReplicaRepository(f.Pool, pg.NewTransactor(f.Pool))
	if _, err := replica.StoreIfNewer(t.Context(), tenancy.ID(cur.TenantID), commercepolicy.Versioned{Version: cur.Version, Policy: cur.Policy}); err != nil {
		t.Fatalf("store the policy in the inventory replica: %v", err)
	}
}
