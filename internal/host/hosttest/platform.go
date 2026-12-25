//go:build integration

package hosttest

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	dispatchapp "github.com/leadkart/leadkart-go/internal/dispatch/app"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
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
	tasksapp "github.com/leadkart/leadkart-go/internal/tasks/app"
)

// platformHTTP wires the Identity Application AND the Platform
// Application against the same testcontainers Postgres.
type PlatformHTTP struct {
	URL    string
	Pool   *pgxpool.Pool
	Issuer *jwt.Issuer
	Id     HTTPFixture
	// accounts is the lead-account store the http seeds companies into (the registration subscriber runs in the worker).
	Accounts *platformadapters.LeadAccountRepository
}

func NewPlatformHTTP(t *testing.T) PlatformHTTP {
	t.Helper()
	pool := StartWiredPostgresForHTTP(t)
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
	hybrid := NewTestHybridCache(t)
	wiring, err := host.WireIdentity(host.NewDeps(pool, hybrid, nil, now), cfg)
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

	requestPurchase := platformcommand.NewRequestPurchaseHandler(leads, platformadapters.NewCustomerPhones(pool, tx), now, func() platformlead.PurchaseID { return platformlead.PurchaseID(ids.NewV7().String()) })
	getAccount := platformquery.NewGetLeadAccountHandler(accounts, now)
	platformApp := platformapp.Application{
		LeadTeam: host.NewProductionHierarchyReader(tx),
		Members:  host.NewProductionHierarchyReader(tx),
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
			SetDiscountRule: platformcommand.NewSetDiscountRuleHandler(catalogue, now),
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
			GetDiscountRule:        platformquery.NewGetDiscountRuleHandler(catalogue),
		},
	}

	// the replay of X-Command-Id is the public chain's (idempotency middleware): the marketplace http tests exercise it
	idem := idempotency.Middleware(idempotency.NewPostgresStore(pool), time.Now, 0, authn.IdempotencyCallerKeyer(wiring.Issuer), SilentLogger())
	srv := httptest.NewServer(idem(host.NewServer(SilentLogger(), wiring.App, platformApp, inventoryapp.Application{}, host.WireCrm(DepsOf(pool, now)), tasksapp.Application{}, dispatchapp.Application{}, ordersapp.Application{}, host.WireNotifications(DepsOf(pool, nil)), host.WireCompanySettings(DepsOf(pool, nil)), wiring.Issuer, wiring.StampValidator, host.WithBulkImports(wiring.BulkImport))))
	t.Cleanup(srv.Close)

	return PlatformHTTP{
		URL:      srv.URL,
		Pool:     pool,
		Accounts: accounts,
		Issuer:   wiring.Issuer,
		Id: HTTPFixture{
			URL:     srv.URL,
			Issuer:  wiring.Issuer,
			Pool:    pool,
			App:     wiring.App,
			Persons: wiring.Persons,
		},
	}
}

// mintBuyerToken builds a tenant-scoped JWT with the marketplace
// Browse + Purchase + Wallet.Read permissions. Substitutes for
// the role-permission-grant flow (which would require a Platform
// admin handler to attach the grants) so the HTTP test can exercise
// the buyer-side surface without setting up admin scaffolding.
func (f PlatformHTTP) MintBuyerToken(t *testing.T, r RegisteredTenant) string {
	t.Helper()
	return f.MintBuyerTokenWith(t, r,
		permission.IdentityPermissions.Marketplace.Leads.Browse,
		permission.IdentityPermissions.Marketplace.Leads.Purchase,
		permission.IdentityPermissions.Marketplace.Wallet.Read)
}

// mintBuyerTokenWith is mintBuyerToken for a member holding exactly perms.
func (f PlatformHTTP) MintBuyerTokenWith(t *testing.T, r RegisteredTenant, perms ...string) string {
	t.Helper()
	session, stamp := identitytest.Session(t, f.Pool, r.PersonID, tenancy.ID(r.TenantID))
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
func (f PlatformHTTP) MintPlatformOperatorToken(t *testing.T) string {
	t.Helper()
	return MintOperatorJWTExact(t, f.Id, "", []string{
		permission.IdentityPermissions.PlatformUnverifiedContacts.Manage,
		permission.IdentityPermissions.Marketplace.Leads.Browse,
		permission.IdentityPermissions.Marketplace.Leads.Purchase,
		permission.IdentityPermissions.PlatformLeadEntitlements.Manage,
		permission.IdentityPermissions.PlatformMarketplaceCatalogue.Manage,
		permission.IdentityPermissions.Marketplace.Wallet.Read,
	}, false)
}

// seedAllowance gives a registered company a lead account on a complimentary entitlement of n free purchases, as the
// registration subscriber and a staff member's entitlement change do in production.
func (f PlatformHTTP) SeedAllowance(t *testing.T, tenantID string, n int) {
	t.Helper()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	id := leadaccount.TenantID(tenantID)
	if _, err := platformcommand.NewInitialiseLeadAccountHandler(f.Accounts, func() time.Time { return now }).Handle(t.Context(),
		platformcommand.InitialiseLeadAccountCommand{TenantID: id, CompanyName: "HTTP Pharma", CompanySlug: "http-" + tenantID[:8]}); err != nil {
		t.Fatalf("initialise account: %v", err)
	}
	e, err := leadaccount.NewEntitlement(leadaccount.ModeComplimentary, &n, nil, nil, leadaccount.BusinessDay(now))
	if err != nil {
		t.Fatalf("entitlement: %v", err)
	}
	if err := f.Accounts.UpdateByID(t.Context(), id, func(a *leadaccount.LeadAccount) (bool, error) {
		return true, a.ChangeEntitlement(e, ids.NewV7().String(), "http seed", now)
	}); err != nil {
		t.Fatalf("change entitlement: %v", err)
	}
}
