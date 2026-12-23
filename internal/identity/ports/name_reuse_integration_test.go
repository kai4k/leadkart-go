//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// ADR 0073 addendum (owner ruling 2026-11-25): a deleted (inactive) role or drug schedule class
// frees its name, but a product SKU never frees up and says so distinctly.

package ports_test

import (
	"net/http"
	"testing"

	csports "github.com/leadkart/leadkart-go/internal/companysettings/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_RoleName_FreesUpOnDelete_AndReactivateCollides(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "rolereuse").AccessToken
	base := "/api/v1/roles"

	old := f.CustomRole(t, tok, "Area Manager", 60)
	// An active collision keeps the existing code.
	if r, _ := f.CreateRoleVia(t, tok, ports.CreateRoleRequest{Name: "Area Manager", HierarchyLevel: 60}); r.Status != http.StatusConflict || hosttest.InvObj(t, r.Body)["error"] != "role_name_taken" {
		t.Fatalf("active duplicate: %d %s, want 409 role_name_taken", r.Status, r.Body)
	}
	if r := f.RoleWrite(t, http.MethodPost, base+"/"+old+"/deactivate", tok, nil); r.Status != http.StatusOK {
		t.Fatalf("deactivate: %d %s", r.Status, r.Body)
	}
	// Deleted: the name is free.
	fresh := f.CustomRole(t, tok, "Area Manager", 60)
	// The old one cannot come back under a taken name.
	r := f.RoleWrite(t, http.MethodPost, base+"/"+old+"/reactivate", tok, nil)
	if r.Status != http.StatusConflict || hosttest.InvObj(t, r.Body)["error"] != "role_name_taken" {
		t.Fatalf("reactivate over a taken name: %d %s, want 409 role_name_taken", r.Status, r.Body)
	}
	// Free the name again: now it can.
	if r := f.RoleWrite(t, http.MethodPost, base+"/"+fresh+"/deactivate", tok, nil); r.Status != http.StatusOK {
		t.Fatalf("deactivate fresh: %d %s", r.Status, r.Body)
	}
	if r := f.RoleWrite(t, http.MethodPost, base+"/"+old+"/reactivate", tok, nil); r.Status != http.StatusOK {
		t.Fatalf("reactivate once free: %d %s", r.Status, r.Body)
	}
}

func TestHTTP_ScheduleClassName_FreesUpOnDelete_AndReactivateCollides(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "classreuse").AccessToken
	post := func(path string, body map[string]any) hosttest.HttpResp {
		return f.AuthedJSON(t, http.MethodPost, path, tok, body)
	}

	old := hosttest.CsDecode[csports.ScheduleClassesDto](t, post(hosttest.CsClasses, map[string]any{"label": "Controlled", "reason": "local rule"}), http.StatusCreated).Class
	if dup := post(hosttest.CsClasses, map[string]any{"label": "controlled", "reason": "again"}); dup.Status != http.StatusUnprocessableEntity {
		t.Fatalf("active duplicate: %d %s, want the existing 422 duplicate", dup.Status, dup.Body)
	}
	hosttest.CsDecode[csports.ScheduleClassesDto](t, post(hosttest.CsClasses+"/"+old.ID+"/deactivate", map[string]any{"reason": "retired"}), http.StatusOK)
	fresh := hosttest.CsDecode[csports.ScheduleClassesDto](t, post(hosttest.CsClasses, map[string]any{"label": "Controlled", "reason": "new"}), http.StatusCreated).Class

	r := post(hosttest.CsClasses+"/"+old.ID+"/reactivate", map[string]any{"reason": "back"})
	if r.Status != http.StatusConflict || hosttest.InvObj(t, r.Body)["error"] != "schedule_class_name_taken" {
		t.Fatalf("reactivate over a taken name: %d %s, want 409 schedule_class_name_taken", r.Status, r.Body)
	}
	hosttest.CsDecode[csports.ScheduleClassesDto](t, post(hosttest.CsClasses+"/"+fresh.ID+"/deactivate", map[string]any{"reason": "retired"}), http.StatusOK)
	hosttest.CsDecode[csports.ScheduleClassesDto](t, post(hosttest.CsClasses+"/"+old.ID+"/reactivate", map[string]any{"reason": "back"}), http.StatusOK)
}

func TestHTTP_ProductSKU_NeverFreesUp_AndSaysWhenAnInactiveProductHoldsIt(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "skureuse").AccessToken
	base := "/api/v1/inventory/products"
	rate := hosttest.HTTPRate(t, f, tok, 1800)
	create := func(sku string) hosttest.HttpResp {
		return f.AuthedJSON(t, http.MethodPost, base, tok, hosttest.InvProductBody(sku, map[string]any{"gst_rate_id": rate}))
	}

	id := hosttest.InvCreateProduct(t, f, tok, "SKU-X", nil)
	if r := create("SKU-X"); r.Status != http.StatusConflict || hosttest.InvObj(t, r.Body)["error"] != "already_exists" {
		t.Fatalf("active holder: %d %s, want 409 already_exists", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, base+"/"+id+"/deactivate", tok, nil); r.Status != http.StatusOK {
		t.Fatalf("deactivate: %d %s", r.Status, r.Body)
	}
	if r := create("SKU-X"); r.Status != http.StatusConflict || hosttest.InvObj(t, r.Body)["error"] != "product_sku_taken_by_inactive" {
		t.Fatalf("inactive holder: %d %s, want 409 product_sku_taken_by_inactive", r.Status, r.Body)
	}
}
