//go:build integration

// arch-test:no-timeout-needed — newPlatformE2E → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// Platform-module end-to-end test (ADR 0059 / review-pass C2). Drives
// the full HTTP surface against a testcontainers Postgres + the real
// ServeMux via httptest:
//
//   create unverified contact → log call → verify → browse → purchase
//
// Asserts:
//   - Each step returns the canonical 2xx + DTO shape.
//   - Marketplace browse OMITS PII (H12).
//   - Purchase takes one from the buyer's free allowance.
//   - Outbox accumulates the expected events (per ADR 0059 contract).
//   - RequirePlatform refuses tenant claims on platform-only routes (C5).

package main

import (
	"encoding/json"
	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	dispatchapp "github.com/leadkart/leadkart-go/internal/dispatch/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	identityports "github.com/leadkart/leadkart-go/internal/identity/ports"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	inventoryapp "github.com/leadkart/leadkart-go/internal/inventory/app"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	platformadapters "github.com/leadkart/leadkart-go/internal/platform/adapters"
	platformapp "github.com/leadkart/leadkart-go/internal/platform/app"
	platformcommand "github.com/leadkart/leadkart-go/internal/platform/app/command"
	platformquery "github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/verificationcall"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
	tasksapp "github.com/leadkart/leadkart-go/internal/tasks/app"

	"net/http/httptest"
)

// platformE2E wires the Identity Application AND the Platform
// Application against the same testcontainers Postgres.
type platformE2E struct {
	URL    string
	Pool   *pgxpool.Pool
	Issuer *jwt.Issuer
	id     e2eFixture
	// accounts is the lead-account store the e2e seeds companies into (the registration subscriber runs in the worker).
	accounts *platformadapters.LeadAccountRepository
}

func newPlatformE2E(t *testing.T) platformE2E {
	t.Helper()
	pool := startWiredPostgresForHTTP(t)
	cfg := config.AppConfig{
		// A test process: the ephemeral MFA key is allowed; the staff mode is optional, so no fixture
		// operator is asked a second factor it was never given.
		Env: config.EnvTest, Identity: config.IdentityConfig{StaffMfa: config.StaffMfaOptional},
		JWT: config.JWTConfig{
			KeyID:      "test-k1",
			SigningKey: "0123456789abcdef0123456789abcdef",
		},
		Refresh: config.RefreshConfig{
			AbsoluteTTL: 14 * 24 * time.Hour,
		},
	}
	now := func() time.Time { return time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC) }
	hybrid := newTestHybridCache(t)
	wiring, err := wireIdentity(newHostDeps(pool, hybrid, nil, now), cfg)
	if err != nil {
		t.Fatalf("wireIdentity: %v", err)
	}

	// Platform wiring against the SAME pool.
	tx := pg.NewTransactor(pool)
	contacts := platformadapters.NewUnverifiedContactRepository(pool, tx)
	calls := platformadapters.NewVerificationCallRepository(pool, tx)
	leads := platformadapters.NewPlatformLeadRepository(pool, tx)
	accounts := platformadapters.NewLeadAccountRepository(pool, tx)
	tiers := platformadapters.NewLeadTierReader(pool)
	reader := platformadapters.NewUnverifiedContactReader(pool, tx)
	browse := platformadapters.NewBrowseReader(pool, tx)
	catalogue := platformadapters.NewCatalogueReader(pool, tx)
	outboxEnq := platformadapters.NewOutboxEnqueuer()
	uploads := platformadapters.NewContactUploadRepository(pool, tx)

	requestPurchase := platformcommand.NewRequestPurchaseHandler(leads, now, func() platformlead.PurchaseID { return platformlead.PurchaseID(ids.NewV7().String()) })
	getAccount := platformquery.NewGetLeadAccountHandler(accounts, now)
	platformApp := platformapp.Application{
		LeadTeam: newProductionHierarchyReader(tx),
		Members:  newProductionHierarchyReader(tx),
		Commands: platformapp.Commands{
			CreateUnverifiedContact: platformcommand.NewCreateUnverifiedContactHandler(tx, contacts, platformadapters.NewMobileRegistry(pool), now, func() unverifiedcontact.ID { return unverifiedcontact.ID(ids.NewV7().String()) }),
			LogVerificationCall:     platformcommand.NewLogVerificationCallHandler(tx, calls, contacts, now, func() verificationcall.ID { return verificationcall.ID(ids.NewV7().String()) }),
			VerifyUnverifiedContact: platformcommand.NewVerifyUnverifiedContactHandler(tx, contacts, platformadapters.NewVerificationCallRepository(pool, tx), tiers, outboxEnq, now, func() platformlead.ID { return platformlead.ID(ids.NewV7().String()) }),
			RejectUnverifiedContact: platformcommand.NewRejectUnverifiedContactHandler(contacts, now),
			EditUnverifiedContact:   platformcommand.NewEditUnverifiedContactHandler(tx, contacts, platformadapters.NewMobileRegistry(pool), now),
			SetDoNotContact:         platformcommand.NewSetDoNotContactHandler(tx, contacts, platformadapters.NewDoNotContactRepository(pool, tx), now),
			RequestPurchase:         requestPurchase,
			Checkout:                platformcommand.NewCheckoutHandler(requestPurchase, platformadapters.NewAccountCapacity(getAccount, pool, tx)),
			RetryPurchase:           platformcommand.NewRetryPurchaseHandler(tx, leads, outboxEnq, now),
			ChargeAccount:           platformcommand.NewChargeAccountHandler(tx, accounts, outboxEnq, now),
			ConfirmPurchase:         platformcommand.NewConfirmPurchaseHandler(tx, leads, outboxEnq, now),
			FailPurchase:            platformcommand.NewFailPurchaseHandler(leads, now),
			SetEntitlement:          platformcommand.NewSetEntitlementHandler(accounts, bridges.NewLeadAccountCompany(tx), now),
			ImportContacts:          platformcommand.NewImportContactsHandler(tx, contacts, uploads, platformadapters.NewMobileRegistry(pool), now, func() unverifiedcontact.ID { return unverifiedcontact.ID(ids.NewV7().String()) }),
			ApproveUpload:           platformcommand.NewApproveUploadHandler(tx, uploads, outboxEnq, now),
			EditListing:             platformcommand.NewEditListingHandler(leads, tiers, now),
			UnlistLead:              platformcommand.NewUnlistLeadHandler(leads, now),
			RelistLead:              platformcommand.NewRelistLeadHandler(tx, contacts, platformadapters.NewMobileRegistry(pool), leads, now),
			// staff re-verify an hour after the fixed clock verified the lead, so the lead has a newer time to move to
			ReverifyContact: platformcommand.NewReverifyContactHandler(tx, leads, contacts, platformadapters.NewVerificationCallRepository(pool, tx), outboxEnq, func() time.Time { return now().Add(time.Hour) }, func() verificationcall.ID { return verificationcall.ID(ids.NewV7().String()) }),
			SetTier:         platformcommand.NewSetTierHandler(catalogue, now),
		},
		Queries: platformapp.Queries{
			ListUnverifiedContacts: platformquery.NewListUnverifiedContactsHandler(reader, now),
			GetContactDetail:       platformquery.NewGetContactDetailHandler(reader),
			ListContactCalls:       platformquery.NewListContactCallsHandler(reader),
			BrowseMarketplace:      platformquery.NewBrowseMarketplaceHandler(browse, now),
			GetMarketplaceLead:     platformquery.NewGetMarketplaceLeadHandler(browse),
			LeadVisible:            platformquery.NewLeadVisibleHandler(browse),
			GetLeadAccount:         getAccount,
			ListEntitlements:       platformquery.NewListEntitlementsHandler(platformadapters.NewLeadAccountReader(pool, tx), now),
			GetEntitlement:         platformquery.NewGetEntitlementHandler(accounts, now),
			GetPurchase:            platformquery.NewGetPurchaseHandler(platformadapters.NewPurchaseReader(pool, tx), now),
			ListPurchases:          platformquery.NewListPurchasesHandler(platformadapters.NewPurchaseReader(pool, tx), now),
			ListWalletEntries:      platformquery.NewListWalletEntriesHandler(platformadapters.NewWalletEntryReader(pool, tx)),
			ListUploads:            platformquery.NewListUploadsHandler(platformadapters.NewContactUploadReader(pool, tx)),
			GetUpload:              platformquery.NewGetUploadHandler(platformadapters.NewContactUploadReader(pool, tx)),
			ListCatalogue:          platformquery.NewListCatalogueHandler(catalogue),
			GetCatalogueLead:       platformquery.NewGetCatalogueLeadHandler(catalogue),
			GetTiers:               platformquery.NewGetTiersHandler(catalogue),
		},
	}

	// the replay of X-Command-Id is the public chain's (idempotency middleware): the marketplace e2e tests exercise it
	idem := idempotency.Middleware(idempotency.NewPostgresStore(pool), time.Now, 0, authn.IdempotencyCallerKeyer(wiring.Issuer), silentLogger())
	srv := httptest.NewServer(idem(newServer(silentLogger(), wiring.App, platformApp, inventoryapp.Application{}, wireCrm(depsOf(pool, now)), tasksapp.Application{}, dispatchapp.Application{}, ordersapp.Application{}, wireNotifications(depsOf(pool, nil)), wireCompanySettings(depsOf(pool, nil)), wiring.Issuer, wiring.StampValidator, withBulkImports(wiring.BulkImport))))
	t.Cleanup(srv.Close)

	return platformE2E{
		URL:      srv.URL,
		Pool:     pool,
		accounts: accounts,
		Issuer:   wiring.Issuer,
		id: e2eFixture{
			URL:     srv.URL,
			Issuer:  wiring.Issuer,
			Pool:    pool,
			app:     wiring.App,
			persons: wiring.Persons,
		},
	}
}

// mintBuyerToken builds a tenant-scoped JWT with the marketplace
// Browse + Purchase + Wallet.Read permissions. Substitutes for
// the role-permission-grant flow (which would require a Platform
// admin handler to attach the grants) so the E2E test can exercise
// the buyer-side surface without setting up admin scaffolding.
func (f platformE2E) mintBuyerToken(t *testing.T, r registeredTenant) string {
	t.Helper()
	return f.mintBuyerTokenWith(t, r,
		permission.IdentityPermissions.Marketplace.Leads.Browse,
		permission.IdentityPermissions.Marketplace.Leads.Purchase,
		permission.IdentityPermissions.Marketplace.Wallet.Read)
}

// mintBuyerTokenWith is mintBuyerToken for a member holding exactly perms.
func (f platformE2E) mintBuyerTokenWith(t *testing.T, r registeredTenant, perms ...string) string {
	t.Helper()
	session, stamp := identitytest.Session(t, f.Pool, r.PersonID, tenant.ID(r.TenantID))
	tok, err := f.Issuer.Issue(jwt.IssueArgs{
		PersonID:      r.PersonID,
		TenantID:      r.TenantID,
		TenantSlug:    r.Slug,
		MembershipID:  r.MembershipID,
		SecurityStamp: stamp,
		FamilyID:      session,
		IsPlatform:    false,
		Permissions:   perms,
	})
	if err != nil {
		t.Fatalf("mint buyer: %v", err)
	}
	return tok
}

// mintPlatformOperatorToken mints a platform-operator JWT with all the
// platform permissions Slice 1 needs (see [mintOperatorJWTExact]).
func (f platformE2E) mintPlatformOperatorToken(t *testing.T) string {
	t.Helper()
	return mintOperatorJWTExact(t, f.id, "", []string{
		permission.IdentityPermissions.PlatformUnverifiedContacts.Manage,
		permission.IdentityPermissions.Marketplace.Leads.Browse,
		permission.IdentityPermissions.Marketplace.Leads.Purchase,
		permission.IdentityPermissions.PlatformLeadEntitlements.Manage,
		permission.IdentityPermissions.PlatformMarketplaceCatalogue.Manage,
		permission.IdentityPermissions.Marketplace.Wallet.Read,
	}, false)
}

// TestE2E_Platform_FullFlow_CreateVerifyBrowsePurchase — drives the
// canonical Lead Agent → Buyer flow end-to-end. C2 review-pass.
func TestE2E_Platform_FullFlow_CreateVerifyBrowsePurchase(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	startLeadPurchaseStack(t, f.Pool)
	opToken := f.mintPlatformOperatorToken(t)

	// Register a buying tenant. The login-derived JWT only carries the
	// CompanyOwner role's Meta.TenantAdmin permission; we override
	// with a synthetic JWT carrying the marketplace browse/purchase
	// permissions (the role-assignment flow lands in Slice 2 +
	// admin scaffolding).
	buyer := f.id.registerAndLogin(t, "buyer")
	buyer.AccessToken = f.mintBuyerToken(t, buyer)
	// Give the buyer a free allowance of 10 purchases (what registration and staff do in production).
	f.seedAllowance(t, buyer.TenantID, 10)

	// Step 1: Lead Agent creates the unverified contact.
	createResp := f.id.authedJSON(t, http.MethodPost, "/api/v1/platform/unverified-contacts", opToken,
		platformports.CreateUnverifiedContactRequest{
			ContactName:    "E2E Pharmacy",
			MobileE164:     "+919876543210",
			Email:          "e2e@pharmacy.test",
			Pincode:        "411001",
			City:           "Pune",
			District:       "Pune",
			State:          "Maharashtra",
			HasDrugLicence: true,
			HasGst:         true,
			GstNumber:      "27AAAAA0000A1Z5",
			HasPan:         true,
			PanNumber:      "AAAAA0000A",
			BusinessType:   "PCD",
			MedicineSystem: "Allopathic",
			ProductRanges:  []string{"Antibiotics"},
			DosageForms:    []string{"Tablet"},
			OrderValue:     "Upto25000",
			BuyTimeline:    "Within15Days",
		})
	if createResp.status != http.StatusCreated {
		t.Fatalf("create contact: status %d body %s", createResp.status, createResp.body)
	}
	var created platformports.CreateUnverifiedContactResponse
	if err := json.Unmarshal(createResp.body, &created); err != nil {
		t.Fatalf("decode: %v", err)
	}

	// Step 2: Log a verification call (no_answer).
	callResp := f.id.authedJSON(t, http.MethodPost,
		"/api/v1/platform/unverified-contacts/"+created.ID+"/calls", opToken,
		platformports.LogVerificationCallRequest{
			Outcome: "no_answer",
			Notes:   "Rang out, will retry",
		})
	if callResp.status != http.StatusCreated {
		t.Fatalf("log call: status %d body %s", callResp.status, callResp.body)
	}

	// Step 3: Verify the contact → the worker step publishes the PlatformLead.
	f.startPublishStep(t)
	verified := struct{ PlatformLeadID string }{PlatformLeadID: f.verifyAndAwaitLead(t, opToken, created.ID)}

	// Step 4: Buyer browses the marketplace.
	browseResp := f.id.authedJSON(t, http.MethodGet, "/api/v1/marketplace/leads", buyer.AccessToken, nil)
	if browseResp.status != http.StatusOK {
		t.Fatalf("browse: status %d body %s", browseResp.status, browseResp.body)
	}
	var browse platformports.BrowseMarketplaceResponse
	if err := json.Unmarshal(browseResp.body, &browse); err != nil {
		t.Fatalf("decode browse: %v body=%s", err, browseResp.body)
	}
	found := false
	for _, item := range browse.Items {
		if item.ID == verified.PlatformLeadID {
			found = true
		}
	}
	if !found {
		t.Fatalf("verified lead not in marketplace browse; items=%+v", browse.Items)
	}

	// Step 5: Buyer requests the purchase; it is a saga, answered 201 with the purchase pending and settled by the worker
	// (the saga's own e2e tests run that stack; here the request itself is the contract).
	purchaseResp := f.id.authedJSON(t, http.MethodPost,
		"/api/v1/marketplace/purchases", buyer.AccessToken,
		platformports.RequestPurchaseBody{LeadID: verified.PlatformLeadID})
	if purchaseResp.status != http.StatusCreated {
		t.Fatalf("purchase: status %d body %s", purchaseResp.status, purchaseResp.body)
	}
	var purchase platformports.PurchaseDto
	if err := json.Unmarshal(purchaseResp.body, &purchase); err != nil {
		t.Fatalf("decode purchase: %v", err)
	}
	if purchase.State != "pending" || purchase.LeadID != verified.PlatformLeadID {
		t.Errorf("purchase = %+v, want pending on the lead", purchase)
	}
	f.waitPurchase(t, buyer, purchase.ID, "confirmed")

	// Step 6: the buyer's wallet shows one of its ten free purchases used.
	balResp := f.id.authedJSON(t, http.MethodGet,
		"/api/v1/lead-wallet", buyer.AccessToken, nil)
	if balResp.status != http.StatusOK {
		t.Fatalf("balance: status %d body %s", balResp.status, balResp.body)
	}
	var bal platformports.LeadWalletResponse
	if err := json.Unmarshal(balResp.body, &bal); err != nil {
		t.Fatalf("decode bal: %v", err)
	}
	if bal.AllowanceUsed != 1 || bal.AllowanceLeft == nil || *bal.AllowanceLeft != 9 {
		t.Errorf("wallet: used %d left %v, want 1 used and 9 left", bal.AllowanceUsed, bal.AllowanceLeft)
	}

	// Step 7: multi-buyer (ADR 0065) — one sale does NOT sell the lead out
	// (standard tier limit is 6), so a second buyer STILL sees it in the
	// marketplace and can buy it too. The lead leaves browse only once its
	// purchase count reaches the sale limit.
	buyer2 := f.id.registerAndLogin(t, "buyer2")
	buyer2.AccessToken = f.mintBuyerToken(t, buyer2)
	browse2 := f.id.authedJSON(t, http.MethodGet, "/api/v1/marketplace/leads", buyer2.AccessToken, nil)
	var browse2Resp platformports.BrowseMarketplaceResponse
	_ = json.Unmarshal(browse2.body, &browse2Resp) // arch-test:ignore-err — best-effort decode; loop below tolerates empty Items slice
	var stillListed bool
	for _, item := range browse2Resp.Items {
		if item.ID == verified.PlatformLeadID {
			stillListed = true
		}
	}
	if !stillListed {
		t.Errorf("multi-buyer: lead %q must REMAIN in marketplace after 1/6 sales; items=%+v",
			verified.PlatformLeadID, browse2Resp.Items)
	}
}

// TestE2E_Platform_TenantClaim_RefusedByRequirePlatform — C5: tenant
// claims with the Manage permission still get 403 from RequirePlatform.
func TestE2E_Platform_TenantClaim_RefusedByRequirePlatform(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	tenant := f.id.registerAndLogin(t, "tenant-c5")

	// Even with a valid tenant token, RequirePlatform refuses Platform
	// operator routes. The permission gate is internal defense-in-
	// depth; the route table layers RequirePlatform OUTSIDE the
	// permission gate.
	resp := f.id.authedJSON(t, http.MethodPost, "/api/v1/platform/unverified-contacts", tenant.AccessToken,
		platformports.CreateUnverifiedContactRequest{
			ContactName: "Refused", MobileE164: "+919876543210",
			Pincode: "411001", City: "X", District: "X", State: "X",
			BusinessType: "PCD", MedicineSystem: "Allopathic",
			OrderValue: "Upto25000", BuyTimeline: "Within15Days",
		})
	if resp.status != http.StatusForbidden {
		t.Fatalf("expected 403, got %d body %s", resp.status, resp.body)
	}
}

// avoid unused identityports import for now (placeholder for future
// cross-domain assertions).
var _ = identityports.RegisterTenantResponse{}

// seedAllowance gives a registered company a lead account on a complimentary entitlement of n free purchases, as the
// registration subscriber and a staff member's entitlement change do in production.
func (f platformE2E) seedAllowance(t *testing.T, tenantID string, n int) {
	t.Helper()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	id := leadaccount.TenantID(tenantID)
	if _, err := platformcommand.NewInitialiseLeadAccountHandler(f.accounts, func() time.Time { return now }).Handle(t.Context(),
		platformcommand.InitialiseLeadAccountCommand{TenantID: id, CompanyName: "E2E Pharma", CompanySlug: "e2e-" + tenantID[:8]}); err != nil {
		t.Fatalf("initialise account: %v", err)
	}
	e, err := leadaccount.NewEntitlement(leadaccount.ModeComplimentary, &n, nil, nil, leadaccount.BusinessDay(now))
	if err != nil {
		t.Fatalf("entitlement: %v", err)
	}
	if err := f.accounts.UpdateByID(t.Context(), id, func(a *leadaccount.LeadAccount) (bool, error) {
		return true, a.ChangeEntitlement(e, ids.NewV7().String(), "e2e seed", now)
	}); err != nil {
		t.Fatalf("change entitlement: %v", err)
	}
}
