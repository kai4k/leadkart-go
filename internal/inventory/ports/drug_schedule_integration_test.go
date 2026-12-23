//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package ports_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	csports "github.com/leadkart/leadkart-go/internal/companysettings/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

func csClassList(t *testing.T, f hosttest.HTTPFixture, tok string) csports.ScheduleClassesDto {
	t.Helper()
	return hosttest.CsDecode[csports.ScheduleClassesDto](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsClasses, tok, nil), http.StatusOK)
}

func labelsOf(l csports.ScheduleClassesDto) []string {
	out := make([]string, 0, len(l.Items))
	for _, c := range l.Items {
		out = append(out, c.Label)
	}
	return out
}

// The drug schedule is the company's own data: the list starts from the market
// defaults, the company adds, renames and deactivates classes (never deletes), an inactive
// class cannot be newly set on a product but one that carries it keeps it, and the mode
// cannot go off while a product carries one.
func TestHTTP_DrugSchedule_TheCompanyOwnsTheClassListAndTheModeRules(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	reg := f.RegisterAndLogin(t, "drugsched")
	tok := reg.AccessToken
	rate := hosttest.HTTPRate(t, f, tok, 500)
	defaults := commercepolicy.Default().DrugSchedule.Classes

	list := csClassList(t, f, tok)
	if len(list.Items) != len(defaults) || list.Mode != commercepolicy.DrugScheduleOptional {
		t.Fatalf("starting list %v mode %q", labelsOf(list), list.Mode)
	}

	// Add, rename; a repeated label (any case) is refused with a stable code.
	added := hosttest.CsDecode[csports.ScheduleClassesDto](t, f.AuthedJSON(t, http.MethodPost, hosttest.CsClasses, tok, map[string]any{"label": "Controlled", "reason": "local rule"}), http.StatusCreated)
	if added.Class == nil || added.Class.Label != "Controlled" {
		t.Fatalf("added %+v", added)
	}
	dup := f.AuthedJSON(t, http.MethodPost, hosttest.CsClasses, tok, map[string]any{"label": "controlled", "reason": "again"})
	if dup.Status != http.StatusUnprocessableEntity || !slices.Equal(hosttest.CsFieldErrors(t, dup)["label"], []string{"duplicate"}) {
		t.Fatalf("a repeated label: %d %s", dup.Status, dup.Body)
	}
	renamed := hosttest.CsDecode[csports.ScheduleClassesDto](t, f.AuthedJSON(t, http.MethodPatch, hosttest.CsClasses+"/"+added.Class.ID, tok, map[string]any{"label": "Restricted", "reason": "clearer"}), http.StatusOK)
	if renamed.Class.Label != "Restricted" || renamed.Class.ID != added.Class.ID {
		t.Fatalf("rename keeps the id: %+v", renamed.Class)
	}
	if r := f.AuthedJSON(t, http.MethodPost, hosttest.CsClasses, tok, map[string]any{"label": "No reason"}); r.Status != http.StatusUnprocessableEntity {
		t.Fatalf("a change needs a reason: %d", r.Status)
	}

	// A product carries the class (the Inventory replica follows the policy).
	hosttest.SyncInventoryReplica(t, f, tok)
	p := hosttest.InvCreateProduct(t, f, tok, "SCH-1", map[string]any{"gst_rate_id": rate, "drug_schedule": added.Class.ID})
	pr := hosttest.InvGetProduct(t, f, tok, p)
	hosttest.InvWant(t, pr, "drug_schedule", added.Class.ID)
	hosttest.InvWant(t, pr, "drug_schedule_label", "Restricted")

	// ADR 0073: deactivating a class in use is allowed. It is idempotent (the policy version only
	// moves once), the product keeps it and its label, and the default list hides it.
	deact := func(id string) csports.ScheduleClassesDto {
		return hosttest.CsDecode[csports.ScheduleClassesDto](t, f.AuthedJSON(t, http.MethodPost, hosttest.CsClasses+"/"+id+"/deactivate", tok, map[string]any{"reason": "retired"}), http.StatusOK)
	}
	off1 := deact(added.Class.ID)
	if off1.Class == nil || off1.Class.Active {
		t.Fatalf("deactivate answers the class, now inactive: %+v", off1.Class)
	}
	if off2 := deact(added.Class.ID); off2.PolicyVersion != off1.PolicyVersion {
		t.Fatalf("a repeated deactivate moved the policy version %d -> %d", off1.PolicyVersion, off2.PolicyVersion)
	}
	if r := f.AuthedJSON(t, http.MethodPost, hosttest.CsClasses+"/"+defaults[0].ID+"/deactivate", tok, map[string]any{}); r.Status != http.StatusUnprocessableEntity {
		t.Fatalf("a deactivate needs a reason: %d", r.Status)
	}
	if got := csClassList(t, f, tok); len(got.Items) != len(defaults) || got.StatusCounts == nil || got.StatusCounts.Inactive != 1 || got.StatusCounts.Active != len(defaults) {
		t.Fatalf("default list %v counts %+v: want the active classes only and 1 inactive in the counts", labelsOf(got), got.StatusCounts)
	}
	inactive := hosttest.CsDecode[csports.ScheduleClassesDto](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsClasses+"?status=inactive", tok, nil), http.StatusOK)
	if len(inactive.Items) != 1 || inactive.Items[0].ID != added.Class.ID || inactive.Items[0].Active {
		t.Fatalf("status=inactive: %+v", inactive.Items)
	}
	if all := hosttest.CsDecode[csports.ScheduleClassesDto](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsClasses+"?status=all", tok, nil), http.StatusOK); len(all.Items) != len(defaults)+1 {
		t.Fatalf("status=all: %v", labelsOf(all))
	}
	if r := f.AuthedJSON(t, http.MethodGet, hosttest.CsClasses+"?status=deleted", tok, nil); r.Status != http.StatusBadRequest {
		t.Fatalf("status=deleted: %d, want 400", r.Status)
	}
	if r := f.AuthedJSON(t, http.MethodDelete, hosttest.CsClasses+"/"+added.Class.ID, tok, map[string]any{"reason": "x"}); r.Status != http.StatusNotFound && r.Status != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE a class: %d, want the route gone", r.Status)
	}

	// Effect: the product that carries the class keeps it and its label; nobody else can take it.
	hosttest.SyncInventoryReplica(t, f, tok)
	pr = hosttest.InvGetProduct(t, f, tok, p)
	hosttest.InvWant(t, pr, "drug_schedule", added.Class.ID)
	hosttest.InvWant(t, pr, "drug_schedule_label", "Restricted")
	if r := f.AuthedJSON(t, http.MethodPatch, "/api/v1/inventory/products/"+p, tok, map[string]any{"drug_schedule": added.Class.ID}); r.Status != http.StatusOK {
		t.Fatalf("a product keeps its inactive class: %d %s", r.Status, r.Body)
	}
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/products", tok, hosttest.InvProductBody("SCH-IN", map[string]any{"gst_rate_id": rate, "drug_schedule": added.Class.ID}))
	if r.Status != http.StatusUnprocessableEntity || !slices.Equal(hosttest.InvFieldCodes(t, r.Body, "drug_schedule"), []string{"inactive"}) {
		t.Fatalf("a new product takes an inactive class: %d %s, want 422 drug_schedule [inactive]", r.Status, r.Body)
	}

	// Reactivate: selectable again, and back in the default list.
	react := hosttest.CsDecode[csports.ScheduleClassesDto](t, f.AuthedJSON(t, http.MethodPost, hosttest.CsClasses+"/"+added.Class.ID+"/reactivate", tok, map[string]any{"reason": "back in use"}), http.StatusOK)
	if react.Class == nil || !react.Class.Active {
		t.Fatalf("reactivate: %+v", react.Class)
	}
	hosttest.SyncInventoryReplica(t, f, tok)
	back := f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/products", tok, hosttest.InvProductBody("SCH-BACK", map[string]any{"gst_rate_id": rate, "drug_schedule": added.Class.ID}))
	if back.Status != http.StatusCreated {
		t.Fatalf("a reactivated class is selectable: %d %s", back.Status, back.Body)
	}
	backID, _ := hosttest.InvObj(t, back.Body)["product_id"].(string)

	// The schedule mode cannot go off while a product carries a class; the SAVE is refused.
	cur := hosttest.CsDecode[csports.SettingsDto](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsSettings, tok, nil), http.StatusOK)
	off := f.AuthedJSON(t, http.MethodPatch, hosttest.CsSettings, tok, hosttest.CsPatch(cur.Version, "retiring the field", map[string]map[string]any{"drug_schedule": {"mode": "off"}}))
	if off.Status != http.StatusUnprocessableEntity || !slices.Equal(hosttest.CsFieldErrors(t, off)["drug_schedule.mode"], []string{"schedule_in_use"}) {
		t.Fatalf("mode off while a product carries a class: %d %s", off.Status, off.Body)
	}

	// Clear the product class (and the other product that took the reactivated class); the mode can then go off.
	for _, id := range []string{p, backID} {
		if r := f.AuthedJSON(t, http.MethodPatch, "/api/v1/inventory/products/"+id, tok, map[string]any{"drug_schedule": ""}); r.Status != http.StatusOK {
			t.Fatalf("clearing the class: %d %s", r.Status, r.Body)
		}
	}
	deact(added.Class.ID)
	if got := csClassList(t, f, tok); len(got.Items) != len(defaults) {
		t.Fatalf("after the deactivation: %v", labelsOf(got))
	}
	cur = hosttest.CsDecode[csports.SettingsDto](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsSettings, tok, nil), http.StatusOK)
	hosttest.CsDecode[csports.SettingsDto](t, f.AuthedJSON(t, http.MethodPatch, hosttest.CsSettings, tok, hosttest.CsPatch(cur.Version, "retiring the field", map[string]map[string]any{"drug_schedule": {"mode": "off"}})), http.StatusOK)

	// Inventory refuses a class under mode off as well: its replica lags the company
	// settings, so the two refusals are paired.
	hosttest.SyncInventoryReplica(t, f, tok)
	r = f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/products", tok, hosttest.InvProductBody("SCH-2", map[string]any{"gst_rate_id": rate, "drug_schedule": defaults[0].ID}))
	if r.Status != http.StatusUnprocessableEntity || !slices.Equal(hosttest.InvFieldCodes(t, r.Body, "drug_schedule"), []string{"schedule_off"}) {
		t.Fatalf("a class under mode off: %d %s", r.Status, r.Body)
	}

	// Required: the company chose it, so a product needs a class; nothing else is blocked.
	cur = hosttest.CsDecode[csports.SettingsDto](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsSettings, tok, nil), http.StatusOK)
	hosttest.CsDecode[csports.SettingsDto](t, f.AuthedJSON(t, http.MethodPatch, hosttest.CsSettings, tok, hosttest.CsPatch(cur.Version, "now mandatory", map[string]map[string]any{"drug_schedule": {"mode": "required"}})), http.StatusOK)
	hosttest.SyncInventoryReplica(t, f, tok)
	r = f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/products", tok, hosttest.InvProductBody("SCH-3", map[string]any{"gst_rate_id": rate}))
	if r.Status != http.StatusUnprocessableEntity || !slices.Equal(hosttest.InvFieldCodes(t, r.Body, "drug_schedule"), []string{"required"}) {
		t.Fatalf("required without a class: %d %s", r.Status, r.Body)
	}
	// Every default class is just data: any of them is accepted, none is special-cased.
	for i, c := range csClassList(t, f, tok).Items {
		if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/products", tok, hosttest.InvProductBody("SCH-C"+string(rune('A'+i)), map[string]any{"gst_rate_id": rate, "drug_schedule": c.ID})); r.Status != http.StatusCreated {
			t.Fatalf("class %q: %d %s", c.Label, r.Status, r.Body)
		}
	}
}

// The company may deactivate every default class; the product form then has none to pick, and
// every class is still there under status=all (nothing is deleted).
func TestHTTP_DrugSchedule_EveryClassCanBeDeactivatedAndNoneIsDeleted(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "drugsched2").AccessToken
	all := csClassList(t, f, tok).Items
	for _, c := range all {
		hosttest.CsDecode[csports.ScheduleClassesDto](t, f.AuthedJSON(t, http.MethodPost, hosttest.CsClasses+"/"+c.ID+"/deactivate", tok, map[string]any{"reason": "this company does not use them"}), http.StatusOK)
	}
	got := csClassList(t, f, tok)
	if len(got.Items) != 0 || got.StatusCounts == nil || got.StatusCounts.Inactive != len(all) || got.StatusCounts.Active != 0 {
		t.Fatalf("list after deactivating every class: %v counts %+v", labelsOf(got), got.StatusCounts)
	}
	every := hosttest.CsDecode[csports.ScheduleClassesDto](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsClasses+"?status=all", tok, nil), http.StatusOK)
	if len(every.Items) != len(all) {
		t.Fatalf("status=all %v, want every class kept", labelsOf(every))
	}
	for _, verb := range []string{"deactivate", "reactivate"} {
		if r := f.AuthedJSON(t, http.MethodPost, hosttest.CsClasses+"/00000000-0000-4000-8000-0000000000aa/"+verb, tok, map[string]any{"reason": "x"}); r.Status != http.StatusNotFound {
			t.Fatalf("%s an unknown class: %d", verb, r.Status)
		}
	}
}

// Review G2 mutant: the class list is company data guarded by tax.manage on every write.
// A member without it is refused on create, rename, deactivate and reactivate (403), and the list is untouched.
func TestHTTP_DrugSchedule_ClassWritesNeedTheTaxManagePermission(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "classgate")
	// An admin-tier role holding company_settings.manage but NOT tax.manage: the nearest
	// grant, which must not open the class list.
	cp := permission.IdentityPermissions.CompanySettings
	plain := hosttest.CsTokenAt(t, f, owner, 10, cp.Read, cp.Manage)
	before := hosttest.CsDecode[csports.ScheduleClassesDto](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsClasses, owner.AccessToken, nil), http.StatusOK)
	if len(before.Items) == 0 {
		t.Fatal("the company starts with a default class list")
	}

	if r := f.AuthedJSON(t, http.MethodPost, hosttest.CsClasses, plain, map[string]any{"label": "Sneaky", "reason": "no right"}); r.Status != http.StatusForbidden {
		t.Fatalf("create without tax.manage: %d %s, want 403", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPatch, hosttest.CsClasses+"/"+before.Items[0].ID, plain, map[string]any{"label": "Renamed", "reason": "no right"}); r.Status != http.StatusForbidden {
		t.Fatalf("rename without tax.manage: %d %s, want 403", r.Status, r.Body)
	}
	for _, verb := range []string{"deactivate", "reactivate"} {
		if r := f.AuthedJSON(t, http.MethodPost, hosttest.CsClasses+"/"+before.Items[0].ID+"/"+verb, plain, map[string]any{"reason": "no right"}); r.Status != http.StatusForbidden {
			t.Fatalf("%s without tax.manage: %d %s, want 403", verb, r.Status, r.Body)
		}
	}
	after := hosttest.CsDecode[csports.ScheduleClassesDto](t, f.AuthedJSON(t, http.MethodGet, hosttest.CsClasses, owner.AccessToken, nil), http.StatusOK)
	if len(after.Items) != len(before.Items) {
		t.Fatalf("a refused write changed the list: %d -> %d", len(before.Items), len(after.Items))
	}
}
