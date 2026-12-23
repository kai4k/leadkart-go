//go:build integration

package hosttest

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	csports "github.com/leadkart/leadkart-go/internal/companysettings/ports"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
)

func InvMove(t *testing.T, f HTTPFixture, tok, batchID, kind string, qty int) HttpResp {
	t.Helper()
	return f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/batches/"+batchID+"/movements", tok,
		InvMovementBody(kind, qty, "http "+kind))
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
