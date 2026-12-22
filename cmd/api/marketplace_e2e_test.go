//go:build integration

// arch-test:raw-sql-reason — the assign walk counts a colleague's notices: no route lists another member's inbox.
// arch-test:no-timeout-needed — newPlatformE2E → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// Marketplace end-to-end tests (design 2026-12-17 w2-marketplace): the company routes under
// /api/v1/marketplace/* and /api/v1/lead-wallet, over the real mux and Postgres.

package main

import (
	"context"
	"encoding/json"
	"github.com/jackc/pgx/v5"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	"github.com/leadkart/leadkart-go/internal/notifications/notificationstest"
	platformcommand "github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
)

// TestE2E_Marketplace_BrowseAsTenant: a holder of marketplace.leads.browse reads the browse on the
// tenant plane, and the retired platform path is gone.
func TestE2E_Marketplace_BrowseAsTenant(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	buyer := f.id.registerAndLogin(t, "mkbrowse")
	buyer.AccessToken = f.mintBuyerToken(t, buyer)

	if r := f.id.authedJSON(t, http.MethodGet, "/api/v1/marketplace/leads", buyer.AccessToken, nil); r.status != http.StatusOK {
		t.Fatalf("browse: %d %s", r.status, r.body)
	}
	if r := f.id.authedJSON(t, http.MethodGet, "/api/v1/lead-wallet", buyer.AccessToken, nil); r.status != http.StatusOK {
		t.Fatalf("wallet: %d %s", r.status, r.body)
	}
	for _, old := range []string{"/api/v1/platform/marketplace/leads", "/api/v1/platform/lead-credits/balance"} {
		if r := f.id.authedJSON(t, http.MethodGet, old, buyer.AccessToken, nil); r.status != http.StatusNotFound && r.status != http.StatusForbidden {
			t.Errorf("retired %s answers %d %s; want it gone", old, r.status, r.body)
		}
	}
}

// TestE2E_Marketplace_PurchaseRefusesOperatorScope: a purchase spends the buyer's own allowance, so an
// operator's X-Tenant-Id is refused.
func TestE2E_Marketplace_PurchaseRefusesOperatorScope(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	b := f.id.registerAndLogin(t, "mkscope")
	op := f.id.mintPlatformTokenWith(t, []string{permission.IdentityPermissions.Marketplace.Leads.Browse, permission.IdentityPermissions.Marketplace.Leads.Purchase}, true)
	r := f.id.doWithHeaders(t, http.MethodPost, "/api/v1/marketplace/purchases", op,
		platformports.RequestPurchaseBody{LeadID: unknownTenantID}, scopeHdr(b.TenantID))
	if r.status != http.StatusForbidden || decodeErrorCode(t, r.body) != "tenant_scope_not_supported" {
		t.Fatalf("purchase under scope: %d %s", r.status, r.body)
	}
}

// TestE2E_Marketplace_PurchaseRefusedWhileImpersonating: an impersonation session never buys.
func TestE2E_Marketplace_PurchaseRefusedWhileImpersonating(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	target := f.registerAndLogin(t, "mkimp")
	_, sess := f.openImpersonation(t, target.TenantID)
	f.requireImpersonationRefused(t, "marketplace purchase", http.MethodPost, "/api/v1/marketplace/purchases", sess.AccessToken,
		platformports.RequestPurchaseBody{LeadID: unknownTenantID, AssignToMembershipID: unknownTenantID})
}

// TestE2E_Marketplace_BrowseUnderOperatorScopeIsARead: an operator's X-Tenant-Id reads the scoped
// company's browse (a read on the tenant plane).
func TestE2E_Marketplace_BrowseUnderOperatorScopeIsARead(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	b := f.id.registerAndLogin(t, "mkread")
	op := f.id.mintPlatformTokenWith(t, []string{permission.IdentityPermissions.Marketplace.Leads.Browse, permission.IdentityPermissions.Marketplace.Leads.Purchase}, true)
	r := f.id.doWithHeaders(t, http.MethodGet, "/api/v1/marketplace/leads", op, nil, scopeHdr(b.TenantID))
	if r.status != http.StatusOK {
		t.Fatalf("browse under scope: %d %s", r.status, r.body)
	}
}

// ----- Entitlement admin (design call 2) -------------------------------------

func entitlementManager(t *testing.T, f platformE2E) string {
	t.Helper()
	return f.id.mintPlatformTokenWith(t, []string{permission.IdentityPermissions.PlatformLeadEntitlements.Manage}, true)
}

func entitlementBody(allowance int) platformports.SetEntitlementRequest {
	cap := 3
	return platformports.SetEntitlementRequest{Mode: "complimentary", AllowanceTotal: &allowance, DailyCap: &cap, Reason: "pilot"}
}

// TestE2E_Entitlement_SetInsideScopeOnly: the PUT names the company in its path and runs inside its scope: with no
// reason it is refused, with one it answers the entitlement as the GET does.
func TestE2E_Entitlement_SetInsideScopeOnly(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	company := f.id.registerAndLogin(t, "entl")
	f.openAccount(t, company)
	op := entitlementManager(t, f)
	path := "/api/v1/platform/lead-entitlements/" + company.TenantID

	r := f.id.doWithHeaders(t, http.MethodPut, path, op, entitlementBody(10), nil)
	if r.status != http.StatusBadRequest || decodeErrorCode(t, r.body) != "tenant_scope_reason_required" {
		t.Fatalf("PUT with no scope reason: %d %s", r.status, r.body)
	}
	reason := map[string]string{"X-Tenant-Scope-Reason": "support ticket 7301"}
	r = f.id.doWithHeaders(t, http.MethodPut, path, op, entitlementBody(10), reason)
	if r.status != http.StatusOK {
		t.Fatalf("PUT inside the scope: %d %s", r.status, r.body)
	}
	got := f.id.doWithHeaders(t, http.MethodGet, path, op, nil, reason)
	if got.status != http.StatusOK || string(got.body) != string(r.body) {
		t.Fatalf("GET %d %s\n  differs from the PUT answer %s", got.status, got.body, r.body)
	}
	var dto platformports.EntitlementDto
	if err := json.Unmarshal(r.body, &dto); err != nil || dto.Mode != "complimentary" || dto.AllowanceTotal == nil || *dto.AllowanceTotal != 10 || dto.SetByPersonID == nil {
		t.Fatalf("entitlement = %+v (%v)", dto, err)
	}
	// a refusal names its field
	bad := entitlementBody(10)
	zero := 0
	bad.AllowanceTotal = &zero
	r = f.id.doWithHeaders(t, http.MethodPut, path, op, bad, reason)
	if r.status != http.StatusUnprocessableEntity || !strings.Contains(string(r.body), `"allowance_total"`) {
		t.Fatalf("allowance 0: %d %s", r.status, r.body)
	}
	// the wallet of the company reads what staff set
	buyer := company
	buyer.AccessToken = f.mintBuyerToken(t, company)
	w := f.id.authedJSON(t, http.MethodGet, "/api/v1/lead-wallet", buyer.AccessToken, nil)
	if w.status != http.StatusOK || !strings.Contains(string(w.body), `"allowance_total":10`) {
		t.Fatalf("wallet: %d %s", w.status, w.body)
	}
}

// TestE2E_Entitlement_TenantClaimRefused: a company's own token never reaches the platform routes.
func TestE2E_Entitlement_TenantClaimRefused(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	company := f.id.registerAndLogin(t, "entlno")
	company.AccessToken = f.mintBuyerToken(t, company)
	for _, p := range []string{"/api/v1/platform/lead-entitlements", "/api/v1/platform/lead-entitlements/" + company.TenantID} {
		if r := f.id.authedJSON(t, http.MethodGet, p, company.AccessToken, nil); r.status != http.StatusForbidden {
			t.Errorf("GET %s with a company token: %d %s, want 403", p, r.status, r.body)
		}
	}
}

// TestE2E_Entitlement_ReplayWritesOnce: the same X-Command-Id answers the first answer and sets nothing again.
func TestE2E_Entitlement_ReplayWritesOnce(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	company := f.id.registerAndLogin(t, "entlrp")
	f.openAccount(t, company)
	op := entitlementManager(t, f)
	path := "/api/v1/platform/lead-entitlements/" + company.TenantID
	hdr := map[string]string{"X-Tenant-Scope-Reason": "support ticket 7302", "X-Command-Id": "0190f1e2-0000-7000-8000-0000000e0001"}
	first := f.id.doWithHeaders(t, http.MethodPut, path, op, entitlementBody(10), hdr)
	second := f.id.doWithHeaders(t, http.MethodPut, path, op, entitlementBody(10), hdr)
	if first.status != http.StatusOK || second.status != http.StatusOK || second.header.Get("X-Idempotent-Replay") != "true" || string(first.body) != string(second.body) {
		t.Fatalf("first %d %s, replay %d %s", first.status, first.body, second.status, second.body)
	}
	set := 0
	for _, et := range messagingtest.EventTypes(messagingtest.DrainOutbox(t.Context(), t, f.Pool)) {
		if et == "platform.lead_entitlement_set.v1" {
			set++
		}
	}
	if set != 1 {
		t.Fatalf("entitlement-set events = %d, want 1", set)
	}
}

// TestE2E_Entitlement_ListPagesEverySort pages the staff list under each offered sort, across the end-date null segment.
func TestE2E_Entitlement_ListPagesEverySort(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	op := entitlementManager(t, f)
	reason := map[string]string{"X-Tenant-Scope-Reason": "support ticket 7303"}
	var companies []registeredTenant
	for i := range 3 {
		c := f.id.registerAndLogin(t, "entlls"+strconv.Itoa(i))
		f.openAccount(t, c)
		companies = append(companies, c)
	}
	// one company has an end date, one an allowance, one neither
	body := entitlementBody(5)
	ends := "2099-01-01"
	body.EndsOn = &ends
	if r := f.id.doWithHeaders(t, http.MethodPut, "/api/v1/platform/lead-entitlements/"+companies[0].TenantID, op, body, reason); r.status != http.StatusOK {
		t.Fatalf("set: %d %s", r.status, r.body)
	}
	for _, sort := range []string{"allowance_used:desc", "ends_on:asc", "company_name:asc"} {
		seen := map[string]bool{}
		cursor := ""
		for page := 0; page < 10; page++ {
			u := "/api/v1/platform/lead-entitlements?page_size=1&sort=" + sort
			if cursor != "" {
				u += "&cursor=" + cursor
			}
			r := f.id.doWithHeaders(t, http.MethodGet, u, op, nil, nil)
			if r.status != http.StatusOK {
				t.Fatalf("%s page %d: %d %s", sort, page, r.status, r.body)
			}
			var resp platformports.ListEntitlementsResponse
			if err := json.Unmarshal(r.body, &resp); err != nil || resp.Sort != sort || len(resp.Items) != 1 {
				t.Fatalf("%s page %d: %v %s", sort, page, err, r.body)
			}
			if seen[resp.Items[0].TenantID] {
				t.Fatalf("%s: company %s seen twice", sort, resp.Items[0].TenantID)
			}
			seen[resp.Items[0].TenantID] = true
			if !resp.HasMore {
				break
			}
			cursor = resp.NextCursor
		}
		for _, c := range companies {
			if !seen[c.TenantID] {
				t.Errorf("%s: company %s never listed (saw %d)", sort, c.TenantID, len(seen))
			}
		}
	}
	// a cursor of another sort is refused
	r := f.id.doWithHeaders(t, http.MethodGet, "/api/v1/platform/lead-entitlements?page_size=1&sort=ends_on:asc", op, nil, nil)
	var resp platformports.ListEntitlementsResponse
	if err := json.Unmarshal(r.body, &resp); err != nil {
		t.Fatalf("decode first page: %v %s", err, r.body)
	}
	r = f.id.doWithHeaders(t, http.MethodGet, "/api/v1/platform/lead-entitlements?sort=company_name:asc&cursor="+resp.NextCursor, op, nil, nil)
	if r.status != http.StatusBadRequest || decodeErrorCode(t, r.body) != "invalid_cursor" {
		t.Fatalf("cross-sort cursor: %d %s", r.status, r.body)
	}
	if r := f.id.doWithHeaders(t, http.MethodGet, "/api/v1/platform/lead-entitlements?sort=bogus", op, nil, nil); r.status != http.StatusBadRequest || decodeErrorCode(t, r.body) != "invalid_sort" {
		t.Fatalf("bogus sort: %d %s", r.status, r.body)
	}
}

// openAccount gives a registered company its (paid, empty) lead account, as the registration subscriber does in the worker.
func (f platformE2E) openAccount(t *testing.T, c registeredTenant) {
	t.Helper()
	now := func() time.Time { return time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC) }
	if _, err := platformcommand.NewInitialiseLeadAccountHandler(f.accounts, now).Handle(t.Context(), platformcommand.InitialiseLeadAccountCommand{
		TenantID: leadaccount.TenantID(c.TenantID), CompanyName: "Company " + c.Slug, CompanySlug: c.Slug,
	}); err != nil {
		t.Fatalf("open account: %v", err)
	}
}

// A registered company with no lead account (its registration event was lost) is not stuck: staff setting its entitlement
// creates the account, named from the company, and the company can then buy.
func TestE2E_Entitlement_SetCreatesTheMissingAccount(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	company := f.id.registerAndLogin(t, "noacct")
	op := entitlementManager(t, f)
	reason := map[string]string{"X-Tenant-Scope-Reason": "support ticket 7302"}

	r := f.id.doWithHeaders(t, http.MethodPut, "/api/v1/platform/lead-entitlements/"+company.TenantID, op, entitlementBody(4), reason)
	var dto platformports.EntitlementDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &dto) != nil || dto.Slug != company.Slug || dto.CompanyName == "" || dto.AllowanceTotal == nil || *dto.AllowanceTotal != 4 {
		t.Fatalf("PUT for a company with no account: %d %s", r.status, r.body)
	}
	missing := f.id.doWithHeaders(t, http.MethodPut, "/api/v1/platform/lead-entitlements/"+unknownTenantID, op, entitlementBody(4), reason)
	if missing.status != http.StatusNotFound {
		t.Errorf("PUT for a company that does not exist: %d %s, want 404", missing.status, missing.body)
	}
}

// inCrmBuyer registers a company whose member browses, buys and keeps a CRM, with an allowance of three.
func (f platformE2E) inCrmBuyer(t *testing.T, slug string) registeredTenant {
	t.Helper()
	b := f.id.registerAndLogin(t, slug)
	b.AccessToken = f.mintBuyerTokenWith(t, b,
		permission.IdentityPermissions.Marketplace.Leads.Browse, permission.IdentityPermissions.Marketplace.Leads.Purchase,
		permission.IdentityPermissions.Crm.Leads.Read, permission.IdentityPermissions.Crm.Leads.Manage)
	f.seedAllowance(t, b.TenantID, 3)
	return b
}

// TestE2E_Marketplace_BuyingLinksThePurchaseToItsCrmLead (Task 13p): a bought lead the company did not hold becomes one CRM lead,
// and the purchase names it, not as an existing one.
func TestE2E_Marketplace_BuyingLinksThePurchaseToItsCrmLead(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	startLeadPurchaseStack(t, f.Pool)
	op := f.mintPlatformOperatorToken(t)
	lead := f.verifiedLead(t, op, "Link Pharma")
	b := f.inCrmBuyer(t, "linkbuyer")

	id := createdID(t, f.requestPurchase(t, b, lead))
	f.waitPurchase(t, b, id, "confirmed")
	var dto platformports.PurchaseDto
	waitFor(t, "the purchase to name its CRM lead", func() bool {
		_, dto = f.purchase(t, b, id)
		return dto.CrmLeadID != nil
	})
	created, err := crmadapters.NewCrmLeadRepository(f.Pool, pg.NewTransactor(f.Pool)).GetBySourcePurchaseID(t.Context(), tenant.ID(b.TenantID), id)
	if err != nil || created.ID().String() != *dto.CrmLeadID || dto.CrmLinkedExisting {
		t.Errorf("purchase crm_lead_id=%v existing=%v, the lead the purchase created %v (%v); want them the same, not an existing one", *dto.CrmLeadID, dto.CrmLinkedExisting, created, err)
	}
}

// TestE2E_Marketplace_BuyingAHeldNumberAttaches (Task 13p, review I3): a company that holds the number buys it like any other: no
// flag, no confirmation. The CRM attaches the purchase to its own lead (still one lead, still its owner) and the purchase says so.
func TestE2E_Marketplace_BuyingAHeldNumberAttaches(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	startLeadPurchaseStack(t, f.Pool)
	op := f.mintPlatformOperatorToken(t)
	const mobile = "+919876500888"
	lead := f.verifiedLeadOf(t, op, platformports.CreateUnverifiedContactRequest{
		ContactName: "Held Twice", MobileE164: mobile, Pincode: "411001", City: "Pune", District: "Pune", State: "Maharashtra",
		HasDrugLicence: true, BusinessType: "PCD", MedicineSystem: "Allopathic", ProductRanges: []string{"Antibiotics"}, DosageForms: []string{"Tablet"}, OrderValue: "Upto25000", BuyTimeline: "Within15Days",
	})
	b := f.inCrmBuyer(t, "attachbuyer")
	typed := f.id.authedJSON(t, http.MethodPost, "/api/v1/crm/leads", b.AccessToken, crmports.CreateLeadRequest{ContactName: "Typed In", PhoneE164: mobile, City: "Pune", Pincode: "411001", BusinessType: "PCD"})
	var held crmports.CreateLeadResponse
	if typed.status != http.StatusCreated || json.Unmarshal(typed.body, &held) != nil {
		t.Fatalf("create the CRM lead: %d %s", typed.status, typed.body)
	}
	repo := crmadapters.NewCrmLeadRepository(f.Pool, pg.NewTransactor(f.Pool))
	before, err := repo.GetByID(t.Context(), tenant.ID(b.TenantID), crmlead.ID(held.ID))
	if err != nil {
		t.Fatalf("read the held lead: %v", err)
	}

	id := createdID(t, f.requestPurchase(t, b, lead))
	f.waitPurchase(t, b, id, "confirmed")
	var dto platformports.PurchaseDto
	waitFor(t, "the purchase to be linked to the lead the company held", func() bool {
		_, dto = f.purchase(t, b, id)
		return dto.CrmLeadID != nil
	})
	if *dto.CrmLeadID != held.ID || !dto.CrmLinkedExisting {
		t.Errorf("purchase crm_lead_id=%s existing=%v, want the held lead %s and true", *dto.CrmLeadID, dto.CrmLinkedExisting, held.ID)
	}
	// the purchase is attached to the held lead (the CRM finds it by its link): no second lead exists for it, and it keeps its owner
	l, err := repo.GetBySourcePurchaseID(t.Context(), tenant.ID(b.TenantID), id)
	if err != nil || l.ID().String() != held.ID {
		t.Fatalf("the CRM lead of the purchase is %v (%v), want the lead the company held, %s", l, err, held.ID)
	}
	if l.AssigneeMembershipID() != before.AssigneeMembershipID() {
		t.Errorf("the held lead's owner changed from %q to %q", before.AssigneeMembershipID(), l.AssigneeMembershipID())
	}
}

// TestE2E_Marketplace_BrowseAndCheckoutDoNotTellWhatTheCrmHolds (review I3, owner: no hint before buying): a buyer whose CRM holds
// the number and one whose CRM does not get the same fields from browse, the lead's page and the purchase, and the same answer to
// buying; hide_in_crm filters nothing.
func TestE2E_Marketplace_BrowseAndCheckoutDoNotTellWhatTheCrmHolds(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	startLeadPurchaseStack(t, f.Pool)
	op := f.mintPlatformOperatorToken(t)
	const mobile = "+919876500999"
	lead := f.verifiedLeadOf(t, op, platformports.CreateUnverifiedContactRequest{
		ContactName: "Same To Both", MobileE164: mobile, Pincode: "411001", City: "Pune", District: "Pune", State: "Maharashtra",
		HasDrugLicence: true, BusinessType: "PCD", MedicineSystem: "Allopathic", ProductRanges: []string{"Antibiotics"}, DosageForms: []string{"Tablet"}, OrderValue: "Upto25000", BuyTimeline: "Within15Days",
	})
	holder, stranger := f.inCrmBuyer(t, "holdbuyer"), f.inCrmBuyer(t, "strangerbuyer")
	if r := f.id.authedJSON(t, http.MethodPost, "/api/v1/crm/leads", holder.AccessToken, crmports.CreateLeadRequest{ContactName: "Typed In", PhoneE164: mobile, City: "Pune", Pincode: "411001", BusinessType: "PCD"}); r.status != http.StatusCreated {
		t.Fatalf("create the CRM lead: %d %s", r.status, r.body)
	}

	keysOf := func(raw []byte) string {
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) != nil {
			t.Fatalf("not an object: %s", raw)
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		return strings.Join(keys, ",")
	}
	itemKeys := func(b registeredTenant) string {
		r := f.id.authedJSON(t, http.MethodGet, "/api/v1/marketplace/leads", b.AccessToken, nil)
		var page struct {
			Items []json.RawMessage `json:"items"`
		}
		if r.status != http.StatusOK || json.Unmarshal(r.body, &page) != nil {
			t.Fatalf("browse: %d %s", r.status, r.body)
		}
		for _, it := range page.Items {
			var id struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(it, &id) == nil && id.ID == lead {
				return keysOf(it)
			}
		}
		t.Fatalf("the lead is not in %s's browse: %s", b.TenantID, r.body)
		return ""
	}
	hk, sk := itemKeys(holder), itemKeys(stranger)
	if hk != sk || strings.Contains(hk, "in_crm") {
		t.Errorf("browse fields differ by what the CRM holds:\n holder   %s\n stranger %s", hk, sk)
	}
	detail := func(b registeredTenant) string {
		r := f.id.authedJSON(t, http.MethodGet, "/api/v1/marketplace/leads/"+lead, b.AccessToken, nil)
		if r.status != http.StatusOK {
			t.Fatalf("lead page: %d %s", r.status, r.body)
		}
		return keysOf(r.body)
	}
	if dh, ds := detail(holder), detail(stranger); dh != ds || strings.Contains(dh, "in_crm") {
		t.Errorf("lead page fields differ by what the CRM holds:\n holder   %s\n stranger %s", dh, ds)
	}
	if r := f.id.authedJSON(t, http.MethodGet, "/api/v1/marketplace/leads?hide_in_crm=true", holder.AccessToken, nil); r.status != http.StatusOK || !strings.Contains(string(r.body), lead) {
		t.Errorf("hide_in_crm filters nothing any more: %d %s, want the lead still listed", r.status, r.body)
	}
	hp, sp := f.requestPurchase(t, holder, lead), f.requestPurchase(t, stranger, lead)
	if hp.status != http.StatusCreated || sp.status != http.StatusCreated || keysOf(hp.body) != keysOf(sp.body) {
		t.Errorf("buying: holder %d %s, stranger %d %s; want the same answer", hp.status, keysOf(hp.body), sp.status, keysOf(sp.body))
	}
}

// assigningBuyer is inCrmBuyer who may also hand a bought lead to a colleague: the CRM's assign permission over the whole company.
func (f platformE2E) assigningBuyer(t *testing.T, slug string) (b registeredTenant, rep, leaver createdMember) {
	t.Helper()
	b = f.id.registerAndLogin(t, slug)
	// with the admin sign-in, before it is traded for the buyer's narrower token
	rep = f.id.createMember(t, b, "rep")
	leaver = f.id.createMember(t, b, "leaver")
	if r := f.id.authedJSON(t, http.MethodPost, "/api/v1/users/"+leaver.membershipID+"/departures", b.AccessToken, ports.MarkUserLeftRequest{Reason: "left"}); r.status != http.StatusOK {
		t.Fatalf("mark the leaver: %d %s", r.status, r.body)
	}
	b.AccessToken = f.mintBuyerTokenWith(t, b,
		permission.IdentityPermissions.Marketplace.Leads.Browse, permission.IdentityPermissions.Marketplace.Leads.Purchase,
		permission.IdentityPermissions.Crm.Leads.Read, permission.IdentityPermissions.Crm.Leads.Manage,
		permission.IdentityPermissions.Crm.Leads.Assign, permission.IdentityPermissions.Crm.Leads.ReadAll,
		permission.IdentityPermissions.Marketplace.Wallet.Read, permission.IdentityPermissions.Marketplace.Purchases.Read)
	f.seedAllowance(t, b.TenantID, 3)
	return b, rep, leaver
}

// TestE2E_Marketplace_BuyAndAssign (Task 14, 2.8): the buyer names a colleague at checkout; the bought lead lands in the CRM
// assigned to them, by the buyer, and the colleague is told. A leaver, or a member of another company, is refused before any charge:
// the wallet and the purchases show nothing.
func TestE2E_Marketplace_BuyAndAssign(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	startLeadPurchaseStack(t, f.Pool)
	op := f.mintPlatformOperatorToken(t)
	b, rep, leaver := f.assigningBuyer(t, "assignbuyer")
	other := f.id.registerAndLogin(t, "assignother")

	lead := f.verifiedLead(t, op, "Assign Pharma")
	// someone who is not a member of the company is refused with nothing spent
	r := f.id.authedJSON(t, http.MethodPost, "/api/v1/marketplace/purchases", b.AccessToken, platformports.RequestPurchaseBody{LeadID: lead, AssignToMembershipID: other.MembershipID})
	if r.status != http.StatusUnprocessableEntity || !strings.Contains(string(r.body), "assignee_not_eligible") {
		t.Fatalf("assigning to another company's member: %d %s, want 422 assignee_not_eligible", r.status, r.body)
	}
	// a member who has left gets the same answer
	r = f.id.authedJSON(t, http.MethodPost, "/api/v1/marketplace/purchases", b.AccessToken, platformports.RequestPurchaseBody{LeadID: lead, AssignToMembershipID: leaver.membershipID})
	if r.status != http.StatusUnprocessableEntity || !strings.Contains(string(r.body), "assignee_not_eligible") {
		t.Fatalf("assigning to a member who has left: %d %s, want 422 assignee_not_eligible", r.status, r.body)
	}
	// and neither refusal charged or took a slot
	var wallet platformports.LeadWalletResponse
	if w := f.id.authedJSON(t, http.MethodGet, "/api/v1/lead-wallet", b.AccessToken, nil); w.status != http.StatusOK || json.Unmarshal(w.body, &wallet) != nil || wallet.AllowanceUsed != 0 {
		t.Fatalf("wallet after the refusals: %d %s, want nothing used", w.status, w.body)
	}
	if p := f.id.authedJSON(t, http.MethodGet, "/api/v1/marketplace/purchases", b.AccessToken, nil); p.status != http.StatusOK || !strings.Contains(string(p.body), `"items":[]`) {
		t.Fatalf("purchases after the refusals: %d %s, want none", p.status, p.body)
	}

	r = f.id.authedJSON(t, http.MethodPost, "/api/v1/marketplace/purchases", b.AccessToken, platformports.RequestPurchaseBody{LeadID: lead, AssignToMembershipID: rep.membershipID})
	id := createdID(t, r)
	f.waitPurchase(t, b, id, "confirmed")

	repo := crmadapters.NewCrmLeadRepository(f.Pool, pg.NewTransactor(f.Pool))
	var assigned string
	waitFor(t, "the bought lead to land with the colleague", func() bool {
		l, err := repo.GetBySourcePurchaseID(t.Context(), tenant.ID(b.TenantID), id)
		if err != nil {
			return false
		}
		assigned = l.AssigneeMembershipID()
		return assigned != ""
	})
	if assigned != rep.membershipID {
		t.Errorf("the bought lead is assigned to %s, want the colleague %s", assigned, rep.membershipID)
	}
	waitFor(t, "the colleague to be told", func() bool {
		var n int
		err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), b.TenantID, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			n, err = notificationstest.CountOfCategory(ctx, tx, tenant.ID(b.TenantID), rep.membershipID, "lead_assigned")
			return err
		})
		return err == nil && n == 1
	})
}

// The same X-Command-Id replays the stored answer of a purchase that names a colleague: one purchase, one use of the allowance, one lead.
func TestE2E_Marketplace_BuyAndAssignReplayWritesOnce(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	startLeadPurchaseStack(t, f.Pool)
	op := f.mintPlatformOperatorToken(t)
	b, rep, _ := f.assigningBuyer(t, "assignreplay")
	lead := f.verifiedLead(t, op, "Assign Replay Pharma")
	hdr := map[string]string{"X-Command-Id": "0192f7a0-0000-7000-8000-00000000a551"}
	body := platformports.RequestPurchaseBody{LeadID: lead, AssignToMembershipID: rep.membershipID}
	first := f.id.doWithHeaders(t, http.MethodPost, "/api/v1/marketplace/purchases", b.AccessToken, body, hdr)
	second := f.id.doWithHeaders(t, http.MethodPost, "/api/v1/marketplace/purchases", b.AccessToken, body, hdr)
	if first.status != http.StatusCreated || second.status != http.StatusCreated || createdID(t, first) != createdID(t, second) {
		t.Fatalf("first %d %s, replay %d %s: want the same purchase twice", first.status, first.body, second.status, second.body)
	}
	f.waitPurchase(t, b, createdID(t, first), "confirmed")
	var wallet platformports.LeadWalletResponse
	if w := f.id.authedJSON(t, http.MethodGet, "/api/v1/lead-wallet", b.AccessToken, nil); json.Unmarshal(w.body, &wallet) != nil || wallet.AllowanceUsed != 1 {
		t.Errorf("wallet %s: allowance used %d, want 1", w.body, wallet.AllowanceUsed)
	}
}

// ----- Checkout of a cart (design call 2.13) ---------------------------------

func (f platformE2E) checkout(t *testing.T, b registeredTenant, body platformports.CheckoutBody, hdr map[string]string) (int, platformports.CheckoutResponse, []byte) {
	t.Helper()
	r := f.id.doWithHeaders(t, http.MethodPost, "/api/v1/marketplace/checkouts", b.AccessToken, body, hdr)
	var out platformports.CheckoutResponse
	if r.status == http.StatusOK && json.Unmarshal(r.body, &out) != nil {
		t.Fatalf("checkout answer: %s", r.body)
	}
	return r.status, out, r.body
}

// A cart buys each lead on its own: the first two are requested and settle, the unknown one is a line of its own, and a replay of
// the command writes once.
func TestE2E_Marketplace_CheckoutReplayWritesOnce(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	startLeadPurchaseStack(t, f.Pool)
	op := f.mintPlatformOperatorToken(t)
	one, two := f.verifiedLead(t, op, "Cart Pharmacy One"), f.verifiedLead(t, op, "Cart Pharmacy Two")
	b := f.buyerWithAllowance(t, "cartbuyer", 5)
	body := platformports.CheckoutBody{LeadIDs: []string{one, unknownTenantID, two}}
	hdr := map[string]string{"X-Command-Id": "0192f7a0-0000-7000-8000-00000000c0df"}

	st, first, raw := f.checkout(t, b, body, hdr)
	if st != http.StatusOK || len(first.Lines) != 3 {
		t.Fatalf("checkout: %d %s", st, raw)
	}
	if first.Lines[0].Result != "requested" || first.Lines[1].Result != "lead_not_found" || first.Lines[2].Result != "requested" || first.Lines[0].PurchaseID == "" || first.Lines[1].PurchaseID != "" {
		t.Fatalf("lines = %+v", first.Lines)
	}
	r := f.id.doWithHeaders(t, http.MethodPost, "/api/v1/marketplace/checkouts", b.AccessToken, body, hdr)
	if r.status != http.StatusOK || r.header.Get("X-Idempotent-Replay") != "true" || string(r.body) != string(raw) {
		t.Fatalf("replay: %d %s (replay header %q)", r.status, r.body, r.header.Get("X-Idempotent-Replay"))
	}
	f.waitPurchase(t, b, first.Lines[0].PurchaseID, "confirmed")
	f.waitPurchase(t, b, first.Lines[2].PurchaseID, "confirmed")
	w := f.id.authedJSON(t, http.MethodGet, "/api/v1/lead-wallet", b.AccessToken, nil)
	var wallet platformports.LeadWalletResponse
	if err := json.Unmarshal(w.body, &wallet); err != nil || wallet.AllowanceUsed != 2 {
		t.Errorf("wallet %s: allowance used %d, want 2 (a replayed checkout writes once)", w.body, wallet.AllowanceUsed)
	}
	// the same cart again is what each line says it is: both leads are the company's already
	st, again, raw := f.checkout(t, b, body, nil)
	if st != http.StatusOK || again.Lines[0].Result != "already_owned" || again.Lines[2].Result != "already_owned" {
		t.Errorf("a second checkout = %d %s, want already_owned lines", st, raw)
	}
}

// A cart that is none, too long or repeats a lead is refused before anything is bought.
func TestE2E_Marketplace_CheckoutRefusesABadCart(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	b := f.buyerWithAllowance(t, "badcart", 5)
	repeat := platformports.CheckoutBody{LeadIDs: []string{unknownTenantID, unknownTenantID}}
	none := platformports.CheckoutBody{LeadIDs: []string{}}
	for name, body := range map[string]platformports.CheckoutBody{"a repeated lead": repeat, "no lead": none} {
		if st, _, raw := f.checkout(t, b, body, nil); st != http.StatusUnprocessableEntity || !strings.Contains(string(raw), "invalid_lines") {
			t.Errorf("%s = %d %s, want 422 invalid_lines", name, st, raw)
		}
	}
}

// A checkout spends the buyer's own allowance, so an operator's X-Tenant-Id is refused.
func TestE2E_Marketplace_CheckoutRefusesOperatorScope(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	b := f.id.registerAndLogin(t, "mkcartscope")
	op := f.id.mintPlatformTokenWith(t, []string{permission.IdentityPermissions.Marketplace.Leads.Browse, permission.IdentityPermissions.Marketplace.Leads.Purchase}, true)
	r := f.id.doWithHeaders(t, http.MethodPost, "/api/v1/marketplace/checkouts", op,
		platformports.CheckoutBody{LeadIDs: []string{unknownTenantID}}, scopeHdr(b.TenantID))
	if r.status != http.StatusForbidden || decodeErrorCode(t, r.body) != "tenant_scope_not_supported" {
		t.Fatalf("checkout under scope: %d %s", r.status, r.body)
	}
}

// An impersonation session never buys, a cart included.
func TestE2E_Marketplace_CheckoutRefusedWhileImpersonating(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	target := f.registerAndLogin(t, "mkcartimp")
	_, sess := f.openImpersonation(t, target.TenantID)
	f.requireImpersonationRefused(t, "marketplace checkout", http.MethodPost, "/api/v1/marketplace/checkouts", sess.AccessToken,
		platformports.CheckoutBody{LeadIDs: []string{unknownTenantID}})
}
