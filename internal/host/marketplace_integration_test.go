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
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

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

// ----- Entitlement admin (design call 2) -------------------------------------

func entitlementManager(t *testing.T, f hosttest.PlatformHTTP) string {
	t.Helper()
	return f.Id.MintPlatformTokenWith(t, []string{permission.IdentityPermissions.PlatformLeadEntitlements.Manage}, true)
}

func entitlementBody(allowance int) platformports.SetEntitlementRequest {
	cap := 3
	return platformports.SetEntitlementRequest{Mode: "complimentary", AllowanceTotal: &allowance, DailyCap: &cap, Reason: "pilot"}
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

// ----- Checkout of a cart (design call 2.13) ---------------------------------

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
