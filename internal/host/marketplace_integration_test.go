//go:build integration

// arch-test:no-timeout-needed — newPlatformHTTP → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// Marketplace end-to-end tests (design 2026-12-17 w2-marketplace): the company routes under
// /api/v1/marketplace/* and /api/v1/lead-wallet, over the real mux and Postgres.

package host_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/notifications/notificationstest"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
)

// TestHTTP_Marketplace_BrowseAsTenant: a holder of marketplace.leads.browse reads the browse on the
// tenant plane, and the retired platform path is gone.
func TestHTTP_Marketplace_BrowseAsTenant(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	buyer := f.Id.RegisterAndLogin(t, "mkbrowse")
	buyer.AccessToken = f.MintBuyerToken(t, buyer)

	if r := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/marketplace/leads", buyer.AccessToken, nil); r.Status != http.StatusOK {
		t.Fatalf("browse: %d %s", r.Status, r.Body)
	}
	if r := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/lead-wallet", buyer.AccessToken, nil); r.Status != http.StatusOK {
		t.Fatalf("wallet: %d %s", r.Status, r.Body)
	}
	for _, old := range []string{"/api/v1/platform/marketplace/leads", "/api/v1/platform/lead-credits/balance"} {
		if r := f.Id.AuthedJSON(t, http.MethodGet, old, buyer.AccessToken, nil); r.Status != http.StatusNotFound && r.Status != http.StatusForbidden {
			t.Errorf("retired %s answers %d %s; want it gone", old, r.Status, r.Body)
		}
	}
}

// TestHTTP_Marketplace_PurchaseRefusesOperatorScope: a purchase spends the buyer's own allowance, so an
// operator's X-Tenant-Id is refused.
func TestHTTP_Marketplace_PurchaseRefusesOperatorScope(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	b := f.Id.RegisterAndLogin(t, "mkscope")
	op := f.Id.MintPlatformTokenWith(t, []string{permission.IdentityPermissions.Marketplace.Leads.Browse, permission.IdentityPermissions.Marketplace.Leads.Purchase}, true)
	r := f.Id.DoWithHeaders(t, http.MethodPost, "/api/v1/marketplace/purchases", op,
		platformports.RequestPurchaseBody{LeadID: hosttest.UnknownTenantID}, hosttest.ScopeHdr(b.TenantID))
	if r.Status != http.StatusForbidden || hosttest.DecodeErrorCode(t, r.Body) != "tenant_scope_not_supported" {
		t.Fatalf("purchase under scope: %d %s", r.Status, r.Body)
	}
}

// TestHTTP_Marketplace_PurchaseRefusedWhileImpersonating: an impersonation session never buys.
func TestHTTP_Marketplace_PurchaseRefusedWhileImpersonating(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	target := f.RegisterAndLogin(t, "mkimp")
	_, sess := f.OpenImpersonation(t, target.TenantID)
	f.RequireImpersonationRefused(t, "marketplace purchase", http.MethodPost, "/api/v1/marketplace/purchases", sess.AccessToken,
		platformports.RequestPurchaseBody{LeadID: hosttest.UnknownTenantID, AssignToMembershipID: hosttest.UnknownTenantID})
}

// TestHTTP_Marketplace_BrowseUnderOperatorScopeIsARead: an operator's X-Tenant-Id reads the scoped
// company's browse (a read on the tenant plane).
func TestHTTP_Marketplace_BrowseUnderOperatorScopeIsARead(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	b := f.Id.RegisterAndLogin(t, "mkread")
	op := f.Id.MintPlatformTokenWith(t, []string{permission.IdentityPermissions.Marketplace.Leads.Browse, permission.IdentityPermissions.Marketplace.Leads.Purchase}, true)
	r := f.Id.DoWithHeaders(t, http.MethodGet, "/api/v1/marketplace/leads", op, nil, hosttest.ScopeHdr(b.TenantID))
	if r.Status != http.StatusOK {
		t.Fatalf("browse under scope: %d %s", r.Status, r.Body)
	}
}

// ----- Entitlement admin (design call 2) -------------------------------------

func entitlementManager(t *testing.T, f hosttest.PlatformHTTP) string {
	t.Helper()
	return f.Id.MintPlatformTokenWith(t, []string{permission.IdentityPermissions.PlatformLeadEntitlements.Manage}, true)
}

func entitlementBody(allowance int) platformports.SetEntitlementRequest {
	cap := 3
	return platformports.SetEntitlementRequest{Mode: "complimentary", AllowanceTotal: &allowance, DailyCap: &cap, Reason: "pilot"}
}

// TestHTTP_Entitlement_SetInsideScopeOnly: the PUT names the company in its path and runs inside its scope: with no
// reason it is refused, with one it answers the entitlement as the GET does.
func TestHTTP_Entitlement_SetInsideScopeOnly(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	company := f.Id.RegisterAndLogin(t, "entl")
	f.OpenAccount(t, company)
	op := entitlementManager(t, f)
	path := "/api/v1/platform/lead-entitlements/" + company.TenantID

	r := f.Id.DoWithHeaders(t, http.MethodPut, path, op, entitlementBody(10), nil)
	if r.Status != http.StatusBadRequest || hosttest.DecodeErrorCode(t, r.Body) != "tenant_scope_reason_required" {
		t.Fatalf("PUT with no scope reason: %d %s", r.Status, r.Body)
	}
	reason := map[string]string{"X-Tenant-Scope-Reason": "support ticket 7301"}
	r = f.Id.DoWithHeaders(t, http.MethodPut, path, op, entitlementBody(10), reason)
	if r.Status != http.StatusOK {
		t.Fatalf("PUT inside the scope: %d %s", r.Status, r.Body)
	}
	got := f.Id.DoWithHeaders(t, http.MethodGet, path, op, nil, reason)
	if got.Status != http.StatusOK || string(got.Body) != string(r.Body) {
		t.Fatalf("GET %d %s\n  differs from the PUT answer %s", got.Status, got.Body, r.Body)
	}
	var dto platformports.EntitlementDto
	if err := json.Unmarshal(r.Body, &dto); err != nil || dto.Mode != "complimentary" || dto.AllowanceTotal == nil || *dto.AllowanceTotal != 10 || dto.SetByPersonID == nil {
		t.Fatalf("entitlement = %+v (%v)", dto, err)
	}
	// a refusal names its field
	bad := entitlementBody(10)
	zero := 0
	bad.AllowanceTotal = &zero
	r = f.Id.DoWithHeaders(t, http.MethodPut, path, op, bad, reason)
	if r.Status != http.StatusUnprocessableEntity || !strings.Contains(string(r.Body), `"allowance_total"`) {
		t.Fatalf("allowance 0: %d %s", r.Status, r.Body)
	}
	// the wallet of the company reads what staff set
	buyer := company
	buyer.AccessToken = f.MintBuyerToken(t, company)
	w := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/lead-wallet", buyer.AccessToken, nil)
	if w.Status != http.StatusOK || !strings.Contains(string(w.Body), `"allowance_total":10`) {
		t.Fatalf("wallet: %d %s", w.Status, w.Body)
	}
}

// TestHTTP_Entitlement_TenantClaimRefused: a company's own token never reaches the platform routes.
func TestHTTP_Entitlement_TenantClaimRefused(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	company := f.Id.RegisterAndLogin(t, "entlno")
	company.AccessToken = f.MintBuyerToken(t, company)
	for _, p := range []string{"/api/v1/platform/lead-entitlements", "/api/v1/platform/lead-entitlements/" + company.TenantID} {
		if r := f.Id.AuthedJSON(t, http.MethodGet, p, company.AccessToken, nil); r.Status != http.StatusForbidden {
			t.Errorf("GET %s with a company token: %d %s, want 403", p, r.Status, r.Body)
		}
	}
}

// TestHTTP_Entitlement_ReplayWritesOnce: the same X-Command-Id answers the first answer and sets nothing again.
func TestHTTP_Entitlement_ReplayWritesOnce(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	company := f.Id.RegisterAndLogin(t, "entlrp")
	f.OpenAccount(t, company)
	op := entitlementManager(t, f)
	path := "/api/v1/platform/lead-entitlements/" + company.TenantID
	hdr := map[string]string{"X-Tenant-Scope-Reason": "support ticket 7302", "X-Command-Id": "0190f1e2-0000-7000-8000-0000000e0001"}
	first := f.Id.DoWithHeaders(t, http.MethodPut, path, op, entitlementBody(10), hdr)
	second := f.Id.DoWithHeaders(t, http.MethodPut, path, op, entitlementBody(10), hdr)
	if first.Status != http.StatusOK || second.Status != http.StatusOK || second.Header.Get("X-Idempotent-Replay") != "true" || string(first.Body) != string(second.Body) {
		t.Fatalf("first %d %s, replay %d %s", first.Status, first.Body, second.Status, second.Body)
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

// TestHTTP_Entitlement_ListPagesEverySort pages the staff list under each offered sort, across the end-date null segment.
func TestHTTP_Entitlement_ListPagesEverySort(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	op := entitlementManager(t, f)
	reason := map[string]string{"X-Tenant-Scope-Reason": "support ticket 7303"}
	var companies []hosttest.RegisteredTenant
	for i := range 3 {
		c := f.Id.RegisterAndLogin(t, "entlls"+strconv.Itoa(i))
		f.OpenAccount(t, c)
		companies = append(companies, c)
	}
	// one company has an end date, one an allowance, one neither
	body := entitlementBody(5)
	ends := "2099-01-01"
	body.EndsOn = &ends
	if r := f.Id.DoWithHeaders(t, http.MethodPut, "/api/v1/platform/lead-entitlements/"+companies[0].TenantID, op, body, reason); r.Status != http.StatusOK {
		t.Fatalf("set: %d %s", r.Status, r.Body)
	}
	for _, sort := range []string{"allowance_used:desc", "ends_on:asc", "company_name:asc"} {
		seen := map[string]bool{}
		cursor := ""
		for page := 0; page < 10; page++ {
			u := "/api/v1/platform/lead-entitlements?page_size=1&sort=" + sort
			if cursor != "" {
				u += "&cursor=" + cursor
			}
			r := f.Id.DoWithHeaders(t, http.MethodGet, u, op, nil, nil)
			if r.Status != http.StatusOK {
				t.Fatalf("%s page %d: %d %s", sort, page, r.Status, r.Body)
			}
			var resp platformports.ListEntitlementsResponse
			if err := json.Unmarshal(r.Body, &resp); err != nil || resp.Sort != sort || len(resp.Items) != 1 {
				t.Fatalf("%s page %d: %v %s", sort, page, err, r.Body)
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
	r := f.Id.DoWithHeaders(t, http.MethodGet, "/api/v1/platform/lead-entitlements?page_size=1&sort=ends_on:asc", op, nil, nil)
	var resp platformports.ListEntitlementsResponse
	if err := json.Unmarshal(r.Body, &resp); err != nil {
		t.Fatalf("decode first page: %v %s", err, r.Body)
	}
	r = f.Id.DoWithHeaders(t, http.MethodGet, "/api/v1/platform/lead-entitlements?sort=company_name:asc&cursor="+resp.NextCursor, op, nil, nil)
	if r.Status != http.StatusBadRequest || hosttest.DecodeErrorCode(t, r.Body) != "invalid_cursor" {
		t.Fatalf("cross-sort cursor: %d %s", r.Status, r.Body)
	}
	if r := f.Id.DoWithHeaders(t, http.MethodGet, "/api/v1/platform/lead-entitlements?sort=bogus", op, nil, nil); r.Status != http.StatusBadRequest || hosttest.DecodeErrorCode(t, r.Body) != "invalid_sort" {
		t.Fatalf("bogus sort: %d %s", r.Status, r.Body)
	}
}

// A registered company with no lead account (its registration event was lost) is not stuck: staff setting its entitlement
// creates the account, named from the company, and the company can then buy.
func TestHTTP_Entitlement_SetCreatesTheMissingAccount(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	company := f.Id.RegisterAndLogin(t, "noacct")
	op := entitlementManager(t, f)
	reason := map[string]string{"X-Tenant-Scope-Reason": "support ticket 7302"}

	r := f.Id.DoWithHeaders(t, http.MethodPut, "/api/v1/platform/lead-entitlements/"+company.TenantID, op, entitlementBody(4), reason)
	var dto platformports.EntitlementDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &dto) != nil || dto.Slug != company.Slug || dto.CompanyName == "" || dto.AllowanceTotal == nil || *dto.AllowanceTotal != 4 {
		t.Fatalf("PUT for a company with no account: %d %s", r.Status, r.Body)
	}
	missing := f.Id.DoWithHeaders(t, http.MethodPut, "/api/v1/platform/lead-entitlements/"+hosttest.UnknownTenantID, op, entitlementBody(4), reason)
	if missing.Status != http.StatusNotFound {
		t.Errorf("PUT for a company that does not exist: %d %s, want 404", missing.Status, missing.Body)
	}
}

// TestHTTP_Marketplace_BuyingLinksThePurchaseToItsCrmLead (Task 13p): a bought lead the company did not hold becomes one CRM lead,
// and the purchase names it, not as an existing one.
func TestHTTP_Marketplace_BuyingLinksThePurchaseToItsCrmLead(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	lead := f.VerifiedLead(t, op, "Link Pharma")
	b := f.InCrmBuyer(t, "linkbuyer")

	id := hosttest.CreatedID(t, f.RequestPurchase(t, b, lead))
	f.WaitPurchase(t, b, id, "confirmed")
	var dto platformports.PurchaseDto
	hosttest.WaitFor(t, "the purchase to name its CRM lead", func() bool {
		_, dto = f.Purchase(t, b, id)
		return dto.CrmLeadID != nil
	})
	created, err := crmadapters.NewCrmLeadRepository(f.Pool, pg.NewTransactor(f.Pool)).GetBySourcePurchaseID(t.Context(), tenancy.ID(b.TenantID), id)
	if err != nil || created.ID().String() != *dto.CrmLeadID || dto.CrmLinkedExisting {
		t.Errorf("purchase crm_lead_id=%v existing=%v, the lead the purchase created %v (%v); want them the same, not an existing one", *dto.CrmLeadID, dto.CrmLinkedExisting, created, err)
	}
}

// TestHTTP_Marketplace_BuyingAHeldNumberAttaches (Task 13p, review I3): a company that holds the number buys it like any other: no
// flag, no confirmation. The CRM attaches the purchase to its own lead (still one lead, still its owner) and the purchase says so.
func TestHTTP_Marketplace_BuyingAHeldNumberAttaches(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	const mobile = "+919876500888"
	lead := f.VerifiedLeadOf(t, op, platformports.CreateUnverifiedContactRequest{
		ContactName: "Held Twice", MobileE164: mobile, Pincode: "411001", City: "Pune", District: "Pune", State: "Maharashtra",
		HasDrugLicence: true, BusinessType: "PCD", MedicineSystem: "Allopathic", ProductRanges: []string{"Antibiotics"}, DosageForms: []string{"Tablet"}, OrderValue: "Upto25000", BuyTimeline: "Within15Days",
	})
	b := f.InCrmBuyer(t, "attachbuyer")
	typed := f.Id.AuthedJSON(t, http.MethodPost, "/api/v1/crm/leads", b.AccessToken, crmports.CreateLeadRequest{ContactName: "Typed In", PhoneE164: mobile, City: "Pune", Pincode: "411001", BusinessType: "PCD"})
	var held crmports.CreateLeadResponse
	if typed.Status != http.StatusCreated || json.Unmarshal(typed.Body, &held) != nil {
		t.Fatalf("create the CRM lead: %d %s", typed.Status, typed.Body)
	}
	repo := crmadapters.NewCrmLeadRepository(f.Pool, pg.NewTransactor(f.Pool))
	before, err := repo.GetByID(t.Context(), tenancy.ID(b.TenantID), crmlead.ID(held.ID))
	if err != nil {
		t.Fatalf("read the held lead: %v", err)
	}

	id := hosttest.CreatedID(t, f.RequestPurchase(t, b, lead))
	f.WaitPurchase(t, b, id, "confirmed")
	var dto platformports.PurchaseDto
	hosttest.WaitFor(t, "the purchase to be linked to the lead the company held", func() bool {
		_, dto = f.Purchase(t, b, id)
		return dto.CrmLeadID != nil
	})
	if *dto.CrmLeadID != held.ID || !dto.CrmLinkedExisting {
		t.Errorf("purchase crm_lead_id=%s existing=%v, want the held lead %s and true", *dto.CrmLeadID, dto.CrmLinkedExisting, held.ID)
	}
	// the purchase is attached to the held lead (the CRM finds it by its link): no second lead exists for it, and it keeps its owner
	l, err := repo.GetBySourcePurchaseID(t.Context(), tenancy.ID(b.TenantID), id)
	if err != nil || l.ID().String() != held.ID {
		t.Fatalf("the CRM lead of the purchase is %v (%v), want the lead the company held, %s", l, err, held.ID)
	}
	if l.AssigneeMembershipID() != before.AssigneeMembershipID() {
		t.Errorf("the held lead's owner changed from %q to %q", before.AssigneeMembershipID(), l.AssigneeMembershipID())
	}
}

// TestHTTP_Marketplace_BrowseAndCheckoutDoNotTellWhatTheCrmHolds (review I3, owner: no hint before buying): a buyer whose CRM holds
// the number and one whose CRM does not get the same fields from browse, the lead's page and the purchase, and the same answer to
// buying; hide_in_crm filters nothing.
func TestHTTP_Marketplace_BrowseAndCheckoutDoNotTellWhatTheCrmHolds(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	const mobile = "+919876500999"
	lead := f.VerifiedLeadOf(t, op, platformports.CreateUnverifiedContactRequest{
		ContactName: "Same To Both", MobileE164: mobile, Pincode: "411001", City: "Pune", District: "Pune", State: "Maharashtra",
		HasDrugLicence: true, BusinessType: "PCD", MedicineSystem: "Allopathic", ProductRanges: []string{"Antibiotics"}, DosageForms: []string{"Tablet"}, OrderValue: "Upto25000", BuyTimeline: "Within15Days",
	})
	holder, stranger := f.InCrmBuyer(t, "holdbuyer"), f.InCrmBuyer(t, "strangerbuyer")
	if r := f.Id.AuthedJSON(t, http.MethodPost, "/api/v1/crm/leads", holder.AccessToken, crmports.CreateLeadRequest{ContactName: "Typed In", PhoneE164: mobile, City: "Pune", Pincode: "411001", BusinessType: "PCD"}); r.Status != http.StatusCreated {
		t.Fatalf("create the CRM lead: %d %s", r.Status, r.Body)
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
	itemKeys := func(b hosttest.RegisteredTenant) string {
		r := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/marketplace/leads", b.AccessToken, nil)
		var page struct {
			Items []json.RawMessage `json:"items"`
		}
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &page) != nil {
			t.Fatalf("browse: %d %s", r.Status, r.Body)
		}
		for _, it := range page.Items {
			var id struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(it, &id) == nil && id.ID == lead {
				return keysOf(it)
			}
		}
		t.Fatalf("the lead is not in %s's browse: %s", b.TenantID, r.Body)
		return ""
	}
	hk, sk := itemKeys(holder), itemKeys(stranger)
	if hk != sk || strings.Contains(hk, "in_crm") {
		t.Errorf("browse fields differ by what the CRM holds:\n holder   %s\n stranger %s", hk, sk)
	}
	detail := func(b hosttest.RegisteredTenant) string {
		r := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/marketplace/leads/"+lead, b.AccessToken, nil)
		if r.Status != http.StatusOK {
			t.Fatalf("lead page: %d %s", r.Status, r.Body)
		}
		return keysOf(r.Body)
	}
	if dh, ds := detail(holder), detail(stranger); dh != ds || strings.Contains(dh, "in_crm") {
		t.Errorf("lead page fields differ by what the CRM holds:\n holder   %s\n stranger %s", dh, ds)
	}
	if r := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/marketplace/leads?hide_in_crm=true", holder.AccessToken, nil); r.Status != http.StatusOK || !strings.Contains(string(r.Body), lead) {
		t.Errorf("hide_in_crm filters nothing any more: %d %s, want the lead still listed", r.Status, r.Body)
	}
	hp, sp := f.RequestPurchase(t, holder, lead), f.RequestPurchase(t, stranger, lead)
	if hp.Status != http.StatusCreated || sp.Status != http.StatusCreated || keysOf(hp.Body) != keysOf(sp.Body) {
		t.Errorf("buying: holder %d %s, stranger %d %s; want the same answer", hp.Status, keysOf(hp.Body), sp.Status, keysOf(sp.Body))
	}
}

// TestHTTP_Marketplace_BuyAndAssign (Task 14, 2.8): the buyer names a colleague at checkout; the bought lead lands in the CRM
// assigned to them, by the buyer, and the colleague is told. A leaver, or a member of another company, is refused before any charge:
// the wallet and the purchases show nothing.
func TestHTTP_Marketplace_BuyAndAssign(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	b, rep, leaver := f.AssigningBuyer(t, "assignbuyer")
	other := f.Id.RegisterAndLogin(t, "assignother")

	lead := f.VerifiedLead(t, op, "Assign Pharma")
	// someone who is not a member of the company is refused with nothing spent
	r := f.Id.AuthedJSON(t, http.MethodPost, "/api/v1/marketplace/purchases", b.AccessToken, platformports.RequestPurchaseBody{LeadID: lead, AssignToMembershipID: other.MembershipID})
	if r.Status != http.StatusUnprocessableEntity || !strings.Contains(string(r.Body), "assignee_not_eligible") {
		t.Fatalf("assigning to another company's member: %d %s, want 422 assignee_not_eligible", r.Status, r.Body)
	}
	// a member who has left gets the same answer
	r = f.Id.AuthedJSON(t, http.MethodPost, "/api/v1/marketplace/purchases", b.AccessToken, platformports.RequestPurchaseBody{LeadID: lead, AssignToMembershipID: leaver.MembershipID})
	if r.Status != http.StatusUnprocessableEntity || !strings.Contains(string(r.Body), "assignee_not_eligible") {
		t.Fatalf("assigning to a member who has left: %d %s, want 422 assignee_not_eligible", r.Status, r.Body)
	}
	// and neither refusal charged or took a slot
	var wallet platformports.LeadWalletResponse
	if w := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/lead-wallet", b.AccessToken, nil); w.Status != http.StatusOK || json.Unmarshal(w.Body, &wallet) != nil || wallet.AllowanceUsed != 0 {
		t.Fatalf("wallet after the refusals: %d %s, want nothing used", w.Status, w.Body)
	}
	if p := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/marketplace/purchases", b.AccessToken, nil); p.Status != http.StatusOK || !strings.Contains(string(p.Body), `"items":[]`) {
		t.Fatalf("purchases after the refusals: %d %s, want none", p.Status, p.Body)
	}

	r = f.Id.AuthedJSON(t, http.MethodPost, "/api/v1/marketplace/purchases", b.AccessToken, platformports.RequestPurchaseBody{LeadID: lead, AssignToMembershipID: rep.MembershipID})
	id := hosttest.CreatedID(t, r)
	f.WaitPurchase(t, b, id, "confirmed")

	repo := crmadapters.NewCrmLeadRepository(f.Pool, pg.NewTransactor(f.Pool))
	var assigned string
	hosttest.WaitFor(t, "the bought lead to land with the colleague", func() bool {
		l, err := repo.GetBySourcePurchaseID(t.Context(), tenancy.ID(b.TenantID), id)
		if err != nil {
			return false
		}
		assigned = l.AssigneeMembershipID()
		return assigned != ""
	})
	if assigned != rep.MembershipID {
		t.Errorf("the bought lead is assigned to %s, want the colleague %s", assigned, rep.MembershipID)
	}
	hosttest.WaitFor(t, "the colleague to be told", func() bool {
		var n int
		err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), tenancy.ID(b.TenantID), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			n, err = notificationstest.CountOfCategory(ctx, tx, tenancy.ID(b.TenantID), rep.MembershipID, "lead_assigned")
			return err
		})
		return err == nil && n == 1
	})
}

// The same X-Command-Id replays the stored answer of a purchase that names a colleague: one purchase, one use of the allowance, one lead.
func TestHTTP_Marketplace_BuyAndAssignReplayWritesOnce(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	b, rep, _ := f.AssigningBuyer(t, "assignreplay")
	lead := f.VerifiedLead(t, op, "Assign Replay Pharma")
	hdr := map[string]string{"X-Command-Id": "0192f7a0-0000-7000-8000-00000000a551"}
	body := platformports.RequestPurchaseBody{LeadID: lead, AssignToMembershipID: rep.MembershipID}
	first := f.Id.DoWithHeaders(t, http.MethodPost, "/api/v1/marketplace/purchases", b.AccessToken, body, hdr)
	second := f.Id.DoWithHeaders(t, http.MethodPost, "/api/v1/marketplace/purchases", b.AccessToken, body, hdr)
	if first.Status != http.StatusCreated || second.Status != http.StatusCreated || hosttest.CreatedID(t, first) != hosttest.CreatedID(t, second) {
		t.Fatalf("first %d %s, replay %d %s: want the same purchase twice", first.Status, first.Body, second.Status, second.Body)
	}
	f.WaitPurchase(t, b, hosttest.CreatedID(t, first), "confirmed")
	var wallet platformports.LeadWalletResponse
	if w := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/lead-wallet", b.AccessToken, nil); json.Unmarshal(w.Body, &wallet) != nil || wallet.AllowanceUsed != 1 {
		t.Errorf("wallet %s: allowance used %d, want 1", w.Body, wallet.AllowanceUsed)
	}
}

// ----- Checkout of a cart (design call 2.13) ---------------------------------

// A cart buys each lead on its own: the first two are requested and settle, the unknown one is a line of its own, and a replay of
// the command writes once.
func TestHTTP_Marketplace_CheckoutReplayWritesOnce(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	one, two := f.VerifiedLead(t, op, "Cart Pharmacy One"), f.VerifiedLead(t, op, "Cart Pharmacy Two")
	b := f.BuyerWithAllowance(t, "cartbuyer", 5)
	body := platformports.CheckoutBody{LeadIDs: []string{one, hosttest.UnknownTenantID, two}}
	hdr := map[string]string{"X-Command-Id": "0192f7a0-0000-7000-8000-00000000c0df"}

	st, first, raw := f.Checkout(t, b, body, hdr)
	if st != http.StatusOK || len(first.Lines) != 3 {
		t.Fatalf("checkout: %d %s", st, raw)
	}
	if first.Lines[0].Result != "requested" || first.Lines[1].Result != "lead_not_found" || first.Lines[2].Result != "requested" || first.Lines[0].PurchaseID == "" || first.Lines[1].PurchaseID != "" {
		t.Fatalf("lines = %+v", first.Lines)
	}
	r := f.Id.DoWithHeaders(t, http.MethodPost, "/api/v1/marketplace/checkouts", b.AccessToken, body, hdr)
	if r.Status != http.StatusOK || r.Header.Get("X-Idempotent-Replay") != "true" || string(r.Body) != string(raw) {
		t.Fatalf("replay: %d %s (replay header %q)", r.Status, r.Body, r.Header.Get("X-Idempotent-Replay"))
	}
	f.WaitPurchase(t, b, first.Lines[0].PurchaseID, "confirmed")
	f.WaitPurchase(t, b, first.Lines[2].PurchaseID, "confirmed")
	w := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/lead-wallet", b.AccessToken, nil)
	var wallet platformports.LeadWalletResponse
	if err := json.Unmarshal(w.Body, &wallet); err != nil || wallet.AllowanceUsed != 2 {
		t.Errorf("wallet %s: allowance used %d, want 2 (a replayed checkout writes once)", w.Body, wallet.AllowanceUsed)
	}
	// the same cart again is what each line says it is: both leads are the company's already
	st, again, raw := f.Checkout(t, b, body, nil)
	if st != http.StatusOK || again.Lines[0].Result != "already_owned" || again.Lines[2].Result != "already_owned" {
		t.Errorf("a second checkout = %d %s, want already_owned lines", st, raw)
	}
}

// A cart that is none, too long or repeats a lead is refused before anything is bought.
func TestHTTP_Marketplace_CheckoutRefusesABadCart(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	b := f.BuyerWithAllowance(t, "badcart", 5)
	repeat := platformports.CheckoutBody{LeadIDs: []string{hosttest.UnknownTenantID, hosttest.UnknownTenantID}}
	none := platformports.CheckoutBody{LeadIDs: []string{}}
	for name, body := range map[string]platformports.CheckoutBody{"a repeated lead": repeat, "no lead": none} {
		if st, _, raw := f.Checkout(t, b, body, nil); st != http.StatusUnprocessableEntity || !strings.Contains(string(raw), "invalid_lines") {
			t.Errorf("%s = %d %s, want 422 invalid_lines", name, st, raw)
		}
	}
}

// A checkout spends the buyer's own allowance, so an operator's X-Tenant-Id is refused.
func TestHTTP_Marketplace_CheckoutRefusesOperatorScope(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	b := f.Id.RegisterAndLogin(t, "mkcartscope")
	op := f.Id.MintPlatformTokenWith(t, []string{permission.IdentityPermissions.Marketplace.Leads.Browse, permission.IdentityPermissions.Marketplace.Leads.Purchase}, true)
	r := f.Id.DoWithHeaders(t, http.MethodPost, "/api/v1/marketplace/checkouts", op,
		platformports.CheckoutBody{LeadIDs: []string{hosttest.UnknownTenantID}}, hosttest.ScopeHdr(b.TenantID))
	if r.Status != http.StatusForbidden || hosttest.DecodeErrorCode(t, r.Body) != "tenant_scope_not_supported" {
		t.Fatalf("checkout under scope: %d %s", r.Status, r.Body)
	}
}

// An impersonation session never buys, a cart included.
func TestHTTP_Marketplace_CheckoutRefusedWhileImpersonating(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	target := f.RegisterAndLogin(t, "mkcartimp")
	_, sess := f.OpenImpersonation(t, target.TenantID)
	f.RequireImpersonationRefused(t, "marketplace checkout", http.MethodPost, "/api/v1/marketplace/checkouts", sess.AccessToken,
		platformports.CheckoutBody{LeadIDs: []string{hosttest.UnknownTenantID}})
}
