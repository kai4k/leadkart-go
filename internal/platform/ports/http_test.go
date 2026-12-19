package ports_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/platform/app"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount/leadaccounttest"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead/platformleadtest"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/verificationcall"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
	"github.com/leadkart/leadkart-go/internal/platform/ports"
)

// fakeVerifier returns its embedded claims (or err) for any token.
type fakeVerifier struct {
	claims *jwt.Claims
	err    error
}

func (f *fakeVerifier) Verify(_ string) (*jwt.Claims, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.claims, nil
}

// alwaysFresh is a stamp validator that always reports fresh.
type alwaysFresh struct{}

func (alwaysFresh) IsFresh(_ context.Context, _, _, _ string) (bool, bool, error) {
	return true, true, nil
}

func silentLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// buildSampleForm returns a valid leadform.Form for seeding.
func buildSampleForm(t *testing.T) (leadform.Form, error) {
	t.Helper()
	return leadform.New(leadform.Input{
		ContactName:    "Acme Pharma",
		MobileE164:     "+919876543210",
		Pincode:        "411001",
		City:           "Pune",
		District:       "Pune",
		State:          "Maharashtra",
		BusinessType:   leadform.BusinessTypePCD,
		MedicineSystem: leadform.MedicineSystemAllopathic,
		OrderValue:     leadform.OrderValueUpto25000,
		BuyTimeline:    leadform.BuyTimelineWithin15Days,
	})
}

// platformClaims builds Claims that satisfy RequirePlatform (is_platform=true,
// slug=platform) plus perms. Subject + SecurityStamp set so freshness guards pass.
func platformClaims(perms []string) *jwt.Claims {
	c := &jwt.Claims{
		TenantID:      ids.NewV7().String(),
		TenantSlug:    authn.PlatformTenantSlug,
		MembershipID:  ids.NewV7().String(),
		SecurityStamp: ids.NewV7().String(),
		FamilyID:      ids.NewV7().String(),
		IsPlatform:    true,
		Permissions:   perms,
	}
	c.Subject = ids.NewV7().String()
	return c
}

// tenantClaims builds Claims for a regular tenant user; RequirePlatform must refuse.
func tenantClaims(perms []string) *jwt.Claims {
	c := &jwt.Claims{
		TenantID:      ids.NewV7().String(),
		TenantSlug:    "acme-pharma",
		MembershipID:  ids.NewV7().String(),
		SecurityStamp: ids.NewV7().String(),
		FamilyID:      ids.NewV7().String(),
		IsPlatform:    false,
		Permissions:   perms,
	}
	c.Subject = ids.NewV7().String()
	return c
}

// buildApp wires a platform Application over in-memory fakes — enough to
// exercise the HTTP layer's wire shapes and middleware composition.
func buildApp(t *testing.T) (app.Application, *platformtest.FakeUnverifiedContactRepository, *platformtest.FakeLeadAccountRepository) {
	t.Helper()
	contacts := platformtest.NewFakeUnverifiedContactRepository()
	leads := platformtest.NewFakePlatformLeadRepository()
	accounts := platformtest.NewFakeLeadAccountRepository()
	outbox := platformtest.NewFakeOutbox()
	calls := platformtest.NewFakeVerificationCallRepository()
	uow := platformtest.NewFakeUnitOfWork(accounts, leads, outbox)
	now := func() time.Time { return time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC) }

	return app.Application{
		Commands: app.Commands{
			CreateUnverifiedContact: command.NewCreateUnverifiedContactHandler(platformtest.NewFakeUnitOfWork(), contacts, platformtest.NewFakeMobileRegistry(contacts), now, func() unverifiedcontact.ID { return unverifiedcontact.ID(ids.NewV7().String()) }),
			LogVerificationCall:     command.NewLogVerificationCallHandler(uow, calls, contacts, now, func() verificationcall.ID { return verificationcall.ID(ids.NewV7().String()) }),
			VerifyUnverifiedContact: command.NewVerifyUnverifiedContactHandler(uow, contacts, platformtest.NewFakeVerificationCallRepository(), platformtest.NewFakeTierReader(), outbox, now, func() platformlead.ID { return platformlead.ID(ids.NewV7().String()) }),
			RejectUnverifiedContact: command.NewRejectUnverifiedContactHandler(contacts, now),
			RequestPurchase:         command.NewRequestPurchaseHandler(leads, now, func() platformlead.PurchaseID { return platformlead.PurchaseID(ids.NewV7().String()) }),
		},
		Queries: app.Queries{
			BrowseMarketplace: query.NewBrowseMarketplaceHandler(platformtest.NewFakeMarketplace(), now),
			GetLeadAccount:    query.NewGetLeadAccountHandler(accounts, now),
			GetContactDetail:  query.NewGetContactDetailHandler(contactsOver{repo: contacts}),
		},
	}, contacts, accounts
}

func wireMux(t *testing.T, claims *jwt.Claims, a app.Application) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	ports.AddRoutes(mux, silentLog(), a, &fakeVerifier{claims: claims}, alwaysFresh{})
	return mux
}

func doRequest(t *testing.T, mux *http.ServeMux, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req := httptest.NewRequestWithContext(t.Context(), method, path, rdr)
	req.Header.Set("Authorization", "Bearer xxx")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// TestHandleCreate_Platform_OK — happy path for a Platform-tier operator (C2).
func TestHandleCreate_Platform_OK(t *testing.T) {
	t.Parallel()

	claims := platformClaims([]string{permission.IdentityPermissions.PlatformUnverifiedContacts.Manage})
	a, _, _ := buildApp(t)
	mux := wireMux(t, claims, a)

	body := ports.CreateUnverifiedContactRequest{
		ContactName:    "Acme Pharma",
		MobileE164:     "+919876543210",
		Pincode:        "411001",
		City:           "Pune",
		District:       "Pune",
		State:          "Maharashtra",
		BusinessType:   "PCD",
		MedicineSystem: "Allopathic",
		OrderValue:     "Upto25000",
		BuyTimeline:    "Within15Days",
	}
	rec := doRequest(t, mux, "POST", "/api/v1/platform/unverified-contacts", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s want 201", rec.Code, rec.Body.String())
	}
	var out ports.CreateUnverifiedContactResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal: %v body=%s", err, rec.Body.String())
	}
	if out.ID == "" || out.State != "new" || out.ContactName == "" || out.Warnings == nil || out.DoNotContactMark.On || out.Duplicates == nil {
		t.Errorf("create answered %+v, want the contact as its GET answers it (id, state new, the form, the mark, no duplicates) and a warnings list", out)
	}
}

// TestHandleCreate_Tenant_RefusedByRequirePlatform — C5+C2: a tenant role with
// the right permission is still refused (is_platform=false).
func TestHandleCreate_Tenant_RefusedByRequirePlatform(t *testing.T) {
	t.Parallel()

	claims := tenantClaims([]string{permission.IdentityPermissions.PlatformUnverifiedContacts.Manage})
	a, _, _ := buildApp(t)
	mux := wireMux(t, claims, a)

	body := ports.CreateUnverifiedContactRequest{
		ContactName: "Should Be Refused",
		MobileE164:  "+919876543210", Pincode: "411001", City: "Pune", District: "Pune", State: "Maharashtra",
		BusinessType: "PCD", MedicineSystem: "Allopathic",
		OrderValue: "Upto25000", BuyTimeline: "Within15Days",
	}
	rec := doRequest(t, mux, "POST", "/api/v1/platform/unverified-contacts", body)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 (RequirePlatform), got %d body=%s", rec.Code, rec.Body.String())
	}
}

// TestHandleListUnverifiedContacts_Tenant_Refused — LIST exposes the whole
// pipeline; a tenant must not reach it (C5).
func TestHandleListUnverifiedContacts_Tenant_Refused(t *testing.T) {
	t.Parallel()

	claims := tenantClaims([]string{permission.IdentityPermissions.PlatformUnverifiedContacts.Manage})
	a, _, _ := buildApp(t)
	mux := wireMux(t, claims, a)

	rec := doRequest(t, mux, "GET", "/api/v1/platform/unverified-contacts", nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d body=%s", rec.Code, rec.Body.String())
	}
}

// TestHandlePurchaseLead_Tenant_HappyPath — purchase is a tenant action;
// confirms RequirePlatform is NOT on the purchase route.
func TestHandlePurchaseLead_Tenant_HappyPath(t *testing.T) {
	t.Parallel()

	claims := tenantClaims([]string{permission.IdentityPermissions.Marketplace.Leads.Purchase})

	contacts := platformtest.NewFakeUnverifiedContactRepository()
	leads := platformtest.NewFakePlatformLeadRepository()
	accounts := platformtest.NewFakeLeadAccountRepository()
	outbox := platformtest.NewFakeOutbox()
	calls := platformtest.NewFakeVerificationCallRepository()
	uow := platformtest.NewFakeUnitOfWork(accounts, leads, outbox)
	now := func() time.Time { return time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC) }

	// Seed a lead and credit balance for the caller's tenant.
	agentID := unverifiedcontact.MembershipID(ids.NewV7().String())
	contactID := unverifiedcontact.ID(ids.NewV7().String())
	leadID := platformlead.ID(ids.NewV7().String())
	form, err := buildSampleForm(t)
	if err != nil {
		t.Fatalf("form: %v", err)
	}
	l, err := platformlead.NewFromUnverifiedContact(leadID, contactID, form, agentID, platformleadtest.Publish(), now())
	if err != nil {
		t.Fatalf("seed lead: %v", err)
	}
	if err := leads.Add(t.Context(), l); err != nil {
		t.Fatalf("seed persist: %v", err)
	}

	n := 10
	leadaccounttest.SeedComplimentary(t, accounts, leadaccount.TenantID(claims.TenantID), &n, now())

	a := app.Application{
		Commands: app.Commands{
			CreateUnverifiedContact: command.NewCreateUnverifiedContactHandler(platformtest.NewFakeUnitOfWork(), contacts, platformtest.NewFakeMobileRegistry(contacts), now, func() unverifiedcontact.ID { return unverifiedcontact.ID(ids.NewV7().String()) }),
			LogVerificationCall:     command.NewLogVerificationCallHandler(uow, calls, contacts, now, func() verificationcall.ID { return verificationcall.ID(ids.NewV7().String()) }),
			VerifyUnverifiedContact: command.NewVerifyUnverifiedContactHandler(uow, contacts, platformtest.NewFakeVerificationCallRepository(), platformtest.NewFakeTierReader(), outbox, now, func() platformlead.ID { return platformlead.ID(ids.NewV7().String()) }),
			RejectUnverifiedContact: command.NewRejectUnverifiedContactHandler(contacts, now),
			RequestPurchase:         command.NewRequestPurchaseHandler(leads, now, func() platformlead.PurchaseID { return platformlead.PurchaseID(ids.NewV7().String()) }),
		},
		Queries: app.Queries{
			BrowseMarketplace: query.NewBrowseMarketplaceHandler(platformtest.NewFakeMarketplace(), now),
			GetLeadAccount:    query.NewGetLeadAccountHandler(accounts, now),
			GetContactDetail:  query.NewGetContactDetailHandler(contactsOver{repo: contacts}),
			GetPurchase:       query.NewGetPurchaseHandler(leadPurchaseReader{leads: leads, lead: leadID}, now),
		},
	}
	mux := wireMux(t, claims, a)

	body := ports.RequestPurchaseBody{LeadID: leadID.String()}
	rec := doRequest(t, mux, "POST", "/api/v1/marketplace/purchases", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s want 201", rec.Code, rec.Body.String())
	}
	var out ports.PurchaseDto
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal: %v body=%s", err, rec.Body.String())
	}
	if out.ID == "" {
		t.Error("purchase id missing")
	}
	if out.LeadID != leadID.String() {
		t.Errorf("LeadID=%q want %q", out.LeadID, leadID)
	}
	// The request answers the purchase as the GET does: pending until the saga settles it.
	if out.State != "pending" {
		t.Errorf("State=%q want pending", out.State)
	}
}

// TestHandleVerify_AlreadyTerminal_409 — H11+C2: ErrContactAlreadyTerminal
// maps to 409 with the right error code.
func TestHandleVerify_AlreadyTerminal_409(t *testing.T) {
	t.Parallel()

	claims := platformClaims([]string{permission.IdentityPermissions.PlatformUnverifiedContacts.Manage})

	// Seed a contact already in a terminal state.
	contacts := platformtest.NewFakeUnverifiedContactRepository()
	leads := platformtest.NewFakePlatformLeadRepository()
	accounts := platformtest.NewFakeLeadAccountRepository()
	outbox := platformtest.NewFakeOutbox()
	calls := platformtest.NewFakeVerificationCallRepository()
	uow := platformtest.NewFakeUnitOfWork(accounts, leads, outbox)
	now := func() time.Time { return time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC) }

	form, err := buildSampleForm(t)
	if err != nil {
		t.Fatalf("form: %v", err)
	}
	agentID := unverifiedcontact.MembershipID(ids.NewV7().String())
	cID := unverifiedcontact.ID(ids.NewV7().String())
	c, err := unverifiedcontact.New(cID, form, agentID, now())
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := c.StartCall(now()); err != nil {
		t.Fatalf("start call: %v", err)
	}
	if err := c.MarkRejected(unverifiedcontact.ReasonOther, "test", agentID, now()); err != nil {
		t.Fatalf("reject: %v", err)
	}
	if err := contacts.Add(t.Context(), c); err != nil {
		t.Fatalf("add: %v", err)
	}

	a := app.Application{
		Commands: app.Commands{
			CreateUnverifiedContact: command.NewCreateUnverifiedContactHandler(platformtest.NewFakeUnitOfWork(), contacts, platformtest.NewFakeMobileRegistry(contacts), now, func() unverifiedcontact.ID { return unverifiedcontact.ID(ids.NewV7().String()) }),
			LogVerificationCall:     command.NewLogVerificationCallHandler(uow, calls, contacts, now, func() verificationcall.ID { return verificationcall.ID(ids.NewV7().String()) }),
			VerifyUnverifiedContact: command.NewVerifyUnverifiedContactHandler(uow, contacts, platformtest.NewFakeVerificationCallRepository(), platformtest.NewFakeTierReader(), outbox, now, func() platformlead.ID { return platformlead.ID(ids.NewV7().String()) }),
			RejectUnverifiedContact: command.NewRejectUnverifiedContactHandler(contacts, now),
			RequestPurchase:         command.NewRequestPurchaseHandler(leads, now, func() platformlead.PurchaseID { return platformlead.PurchaseID(ids.NewV7().String()) }),
		},
		Queries: app.Queries{
			BrowseMarketplace: query.NewBrowseMarketplaceHandler(platformtest.NewFakeMarketplace(), now),
			GetLeadAccount:    query.NewGetLeadAccountHandler(accounts, now),
			GetContactDetail:  query.NewGetContactDetailHandler(contactsOver{repo: contacts}),
		},
	}
	mux := wireMux(t, claims, a)

	rec := doRequest(t, mux, "POST", "/api/v1/platform/unverified-contacts/"+cID.String()+"/verify", ports.VerifyUnverifiedContactRequest{Tier: "standard", ConsentGiven: true})
	if rec.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s want 409", rec.Code, rec.Body.String())
	}
	var out httpanswer.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal: %v body=%s", err, rec.Body.String())
	}
	if out.Error != ports.ErrCodeContactAlreadyTerminal {
		t.Errorf("error=%q want %q", out.Error, ports.ErrCodeContactAlreadyTerminal)
	}
}

// keeps errors imported when tests are sliced
var _ = errors.New

// leadPurchaseReader reads a purchase off one lead in the fake repository, as the Postgres reader reads the row.
type leadPurchaseReader struct {
	leads *platformtest.FakePlatformLeadRepository
	lead  platformlead.ID
}

func (r leadPurchaseReader) GetPurchase(ctx context.Context, tenant platformlead.TenantID, id platformlead.PurchaseID) (query.PurchaseRecord, error) {
	l, err := r.leads.GetByID(ctx, r.lead)
	if err != nil {
		return query.PurchaseRecord{}, err
	}
	p, ok := l.Purchase(id)
	if !ok || p.TenantID() != tenant {
		return query.PurchaseRecord{}, platformlead.ErrPurchaseNotFound
	}
	return query.PurchaseRecord{Purchase: p.Snapshot()}, nil
}

// A company with no lead account (its registration event was lost) is refused as one with no allowance and paid mode off,
// before any slot of the lead is held.
func TestHandleRequestPurchase_CompanyWithoutAccountIsRefusedBeforeASlotIsHeld(t *testing.T) {
	t.Parallel()
	claims := tenantClaims([]string{permission.IdentityPermissions.Marketplace.Leads.Purchase})
	a, _, _ := buildApp(t)
	mux := wireMux(t, claims, a)

	rec := doRequest(t, mux, "POST", "/api/v1/marketplace/purchases", ports.RequestPurchaseBody{LeadID: ids.NewV7().String()})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "paid_mode_unavailable") {
		t.Fatalf("status=%d body=%s, want 409 paid_mode_unavailable", rec.Code, rec.Body.String())
	}
}

// contactsOver reads the contacts a fake repository holds as the console's detail query does (the parts the handlers' tests look at).
type contactsOver struct {
	repo *platformtest.FakeUnverifiedContactRepository
}

func (c contactsOver) GetContact(ctx context.Context, id unverifiedcontact.ID) (query.ContactDetail, error) {
	u, err := c.repo.GetByID(ctx, id)
	if err != nil {
		return query.ContactDetail{}, query.ErrContactNotFound
	}
	f := u.Form()
	return query.ContactDetail{UnverifiedContactView: query.UnverifiedContactView{
		ID: id.String(), State: u.State().String(), ContactName: f.ContactName(), MobileE164: f.MobileE164(), City: f.City(), StateGeo: f.State(),
		CreatedAt: u.CreatedAt(), DoNotContact: u.DoNotContact().On,
	}}, nil
}

func (contactsOver) ListContactCalls(context.Context, unverifiedcontact.ID, listquery.Sort, pagination.Cursor, int) ([]query.ContactCall, error) {
	return nil, nil
}

type failingContacts struct{ contactsOver }

func (failingContacts) GetContact(context.Context, unverifiedcontact.ID) (query.ContactDetail, error) {
	return query.ContactDetail{}, errors.New("read replica away")
}

// A create that committed answers 201 with the id alone when the read after it fails: never a failure the client would retry.
func TestHandleCreate_ReadAfterWriteFailsStill201WithTheID(t *testing.T) {
	t.Parallel()
	claims := platformClaims([]string{permission.IdentityPermissions.PlatformUnverifiedContacts.Manage})
	a, contacts, _ := buildApp(t)
	a.Queries.GetContactDetail = query.NewGetContactDetailHandler(failingContacts{contactsOver{repo: contacts}})
	body := ports.CreateUnverifiedContactRequest{
		ContactName: "Ramesh", MobileE164: "+919876500001", Pincode: "411001", City: "Pune", District: "Pune", State: "Maharashtra",
		BusinessType: "PCD", MedicineSystem: "Allopathic", OrderValue: "Upto25000", BuyTimeline: "Within15Days",
	}
	rec := doRequest(t, wireMux(t, claims, a), "POST", "/api/v1/platform/unverified-contacts", body)
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusCreated || out["id"] == "" || out["id"] == nil || len(out) != 1 {
		t.Fatalf("create with a failed read = %d %s, want 201 {id}", rec.Code, rec.Body.String())
	}
}
