//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// ADR 0073 (owner ruling 2026-11-24): products, roles and drug schedule classes go inactive and
// come back; none is deleted. Each resource: deactivate answers the updated record, the default
// list hides it, ?status=inactive shows it, the effect is enforced, reactivate undoes it.

package ports_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// lifecycleList lists path with ?status= (empty: no parameter) and returns the ids of the
// records under itemsKey plus the status_counts of the response (nil when absent).
func lifecycleList(t *testing.T, f hosttest.HTTPFixture, tok, path, status, itemsKey, idKey string) (ids []string, counts map[string]any) {
	t.Helper()
	url := path
	if status != "" {
		url += "?status=" + status
	}
	resp := f.AuthedJSON(t, http.MethodGet, url, tok, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("GET %s: status %d body %s", url, resp.Status, resp.Body)
	}
	body := hosttest.InvObj(t, resp.Body)
	items, _ := body[itemsKey].([]any)
	for _, it := range items {
		row, _ := it.(map[string]any)
		id, _ := row[idKey].(string)
		ids = append(ids, id)
	}
	counts, _ = body["status_counts"].(map[string]any)
	return ids, counts
}

func TestHTTP_Product_InactiveNotDeleted(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "prodinact").AccessToken
	keep := hosttest.InvCreateProduct(t, f, tok, "KEEP-1", nil)
	gone := hosttest.InvCreateProduct(t, f, tok, "OFF-1", nil)
	live := time.Now().UTC().AddDate(1, 0, 0)
	base := "/api/v1/inventory/products"

	// A batch with stock exists before the product goes inactive; it must survive.
	resp := hosttest.InvAddBatch(t, f, tok, gone, "BEFORE", live, map[string]any{"initial_quantity": 7})
	if resp.Status != http.StatusCreated {
		t.Fatalf("seed batch: %d %s", resp.Status, resp.Body)
	}

	// The DELETE route is gone.
	if r := f.AuthedJSON(t, http.MethodDelete, base+"/"+gone, tok, nil); r.Status != http.StatusMethodNotAllowed && r.Status != http.StatusNotFound {
		t.Fatalf("DELETE product: status %d, want the route gone (404/405)", r.Status)
	}

	// Deactivate answers the updated product, and repeating it answers the same.
	for range 2 {
		r := f.AuthedJSON(t, http.MethodPost, base+"/"+gone+"/deactivate", tok, nil)
		if r.Status != http.StatusOK {
			t.Fatalf("deactivate: status %d body %s", r.Status, r.Body)
		}
		hosttest.InvWant(t, hosttest.InvObj(t, r.Body), "is_active", false)
	}

	// Hidden from the default list, shown by status=inactive, both by status=all.
	ids, counts := lifecycleList(t, f, tok, base, "", "items", "id")
	if hosttest.ContainsID(ids, gone) || !hosttest.ContainsID(ids, keep) {
		t.Fatalf("default list %v: want the active product only", ids)
	}
	if counts == nil || counts["active"] != float64(1) || counts["inactive"] != float64(1) {
		t.Fatalf("status_counts %v, want 1 active and 1 inactive whatever the filter", counts)
	}
	if ids, _ = lifecycleList(t, f, tok, base, "inactive", "items", "id"); len(ids) != 1 || ids[0] != gone {
		t.Fatalf("status=inactive %v, want only the inactive product", ids)
	}
	if ids, _ = lifecycleList(t, f, tok, base, "all", "items", "id"); len(ids) != 2 {
		t.Fatalf("status=all %v, want both", ids)
	}
	if r := f.AuthedJSON(t, http.MethodGet, base+"?status=deleted", tok, nil); r.Status != http.StatusBadRequest {
		t.Fatalf("status=deleted: %d, want 400 invalid_status_filter", r.Status)
	}

	// Effect: still readable with its stock, and it takes no new batch.
	p := hosttest.InvGetProduct(t, f, tok, gone)
	hosttest.InvWant(t, p, "is_active", false)
	hosttest.InvWant(t, p, "stock_on_hand", 7)
	r := hosttest.InvAddBatch(t, f, tok, gone, "AFTER", live, nil)
	if r.Status != http.StatusConflict || hosttest.InvObj(t, r.Body)["error"] != "product_inactive" {
		t.Fatalf("add batch to an inactive product: %d %s, want 409 product_inactive", r.Status, r.Body)
	}
	if n := hosttest.InvBatchCount(t, f, tok, gone); n != 1 {
		t.Fatalf("batches after the refused add: %d, want the 1 that existed", n)
	}

	// Reactivate: back in the default list, takes a batch again; repeating is a no-op 200.
	for range 2 {
		r := f.AuthedJSON(t, http.MethodPost, base+"/"+gone+"/reactivate", tok, nil)
		if r.Status != http.StatusOK {
			t.Fatalf("reactivate: status %d body %s", r.Status, r.Body)
		}
		hosttest.InvWant(t, hosttest.InvObj(t, r.Body), "is_active", true)
	}
	if ids, _ = lifecycleList(t, f, tok, base, "", "items", "id"); !hosttest.ContainsID(ids, gone) {
		t.Fatalf("default list after reactivate %v, want it back", ids)
	}
	if r := hosttest.InvAddBatch(t, f, tok, gone, "AFTER", live, nil); r.Status != http.StatusCreated {
		t.Fatalf("add batch after reactivate: %d %s", r.Status, r.Body)
	}

	// Unknown product: 404 on both transitions.
	missing := "019f0000-0000-7000-8000-000000000000"
	for _, verb := range []string{"deactivate", "reactivate"} {
		if r := f.AuthedJSON(t, http.MethodPost, base+"/"+missing+"/"+verb, tok, nil); r.Status != http.StatusNotFound {
			t.Fatalf("%s unknown product: %d, want 404", verb, r.Status)
		}
	}
}

func TestHTTP_Role_InactiveNotDeleted(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "roleinact")
	tok := owner.AccessToken
	keep := f.CustomRole(t, tok, "Keep Role", 60)
	off := f.CustomRole(t, tok, "Off Role", 60)
	member := f.CreateMember(t, owner, "assignee")
	base := "/api/v1/roles"

	if r := f.RoleWrite(t, http.MethodDelete, base+"/"+off, tok, nil); r.Status != http.StatusMethodNotAllowed && r.Status != http.StatusNotFound {
		t.Fatalf("DELETE role: status %d, want the route gone (404/405)", r.Status)
	}

	// Deactivate answers the updated role; repeating answers the same (a no-op).
	for range 2 {
		r := f.RoleWrite(t, http.MethodPost, base+"/"+off+"/deactivate", tok, nil)
		if r.Status != http.StatusOK {
			t.Fatalf("deactivate: status %d body %s", r.Status, r.Body)
		}
		hosttest.InvWant(t, hosttest.InvObj(t, r.Body), "is_active", false)
	}

	// Hidden from the default list, shown by status=inactive, both by status=all; counts whatever the filter.
	ids, counts := lifecycleList(t, f, tok, base, "", "roles", "id")
	if hosttest.ContainsID(ids, off) || !hosttest.ContainsID(ids, keep) {
		t.Fatalf("default list: want the active role and not the inactive one")
	}
	if counts == nil || counts["inactive"] != float64(1) || counts["active"].(float64) < 2 {
		t.Fatalf("status_counts %v, want 1 inactive and the active roles", counts)
	}
	if ids, _ = lifecycleList(t, f, tok, base, "inactive", "roles", "id"); len(ids) != 1 || ids[0] != off {
		t.Fatalf("status=inactive %v, want only the inactive role", ids)
	}
	if ids, _ = lifecycleList(t, f, tok, base, "all", "roles", "id"); !hosttest.ContainsID(ids, off) || !hosttest.ContainsID(ids, keep) {
		t.Fatalf("status=all %v, want both", ids)
	}
	if r := f.AuthedJSON(t, http.MethodGet, base+"?status=deleted", tok, nil); r.Status != http.StatusBadRequest {
		t.Fatalf("status=deleted: %d, want 400 invalid_status_filter", r.Status)
	}

	// Effect: still readable, takes no new holder; reactivate makes it assignable again.
	if got := f.RoleDto(t, tok, off); got.IsActive {
		t.Fatal("GET of an inactive role reads as active")
	}
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+member.MembershipID+"/roles", tok, ports.AssignUserRoleRequest{RoleID: off})
	if r.Status != http.StatusConflict || hosttest.InvObj(t, r.Body)["error"] != "role_inactive" {
		t.Fatalf("assign an inactive role: %d %s, want 409 role_inactive", r.Status, r.Body)
	}
	for range 2 {
		r := f.RoleWrite(t, http.MethodPost, base+"/"+off+"/reactivate", tok, nil)
		if r.Status != http.StatusOK {
			t.Fatalf("reactivate: status %d body %s", r.Status, r.Body)
		}
		hosttest.InvWant(t, hosttest.InvObj(t, r.Body), "is_active", true)
	}
	if ids, _ = lifecycleList(t, f, tok, base, "", "roles", "id"); !hosttest.ContainsID(ids, off) {
		t.Fatal("default list after reactivate: the role is not back")
	}
	f.AssignRole(t, tok, member.MembershipID, off)

	// A system role cannot be made inactive; an unknown role is 404.
	system := f.RoleIDByName(t, tok, "Company Owner")
	if r := f.RoleWrite(t, http.MethodPost, base+"/"+system+"/deactivate", tok, nil); r.Status != http.StatusConflict {
		t.Fatalf("deactivate a system role: %d %s, want 409", r.Status, r.Body)
	}
	for _, verb := range []string{"deactivate", "reactivate"} {
		if r := f.RoleWrite(t, http.MethodPost, base+"/019f0000-0000-7000-8000-000000000000/"+verb, tok, nil); r.Status != http.StatusNotFound {
			t.Fatalf("%s unknown role: %d, want 404", verb, r.Status)
		}
	}
}
