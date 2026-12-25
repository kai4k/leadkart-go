package ports_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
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
	"gopkg.in/yaml.v3"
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
			RequestPurchase:         command.NewRequestPurchaseHandler(leads, platformtest.FakeOwnCustomers{}, now, func() platformlead.PurchaseID { return platformlead.PurchaseID(ids.NewV7().String()) }),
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
			RequestPurchase:         command.NewRequestPurchaseHandler(leads, platformtest.FakeOwnCustomers{}, now, func() platformlead.PurchaseID { return platformlead.PurchaseID(ids.NewV7().String()) }),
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

// TestArch_ guard against Go 1.22+ ServeMux pattern-conflict panics.
// Mirror of internal/identity/ports/route_registration_test.go.

type stubVerifier struct{}

//nolint:nilnil // stub-test-double; method body unreachable in this arch test
func (stubVerifier) Verify(string) (*jwt.Claims, error) { return nil, nil }

type stubStampValidator struct{}

func (stubStampValidator) IsFresh(context.Context, string, string, string) (bool, bool, error) {
	return true, true, nil
}

// TestArch_RouteRegistration_NoConflicts wires AddRoutes on a fresh ServeMux
// and fails on any pattern-overlap panic.
func TestArch_RouteRegistration_NoConflicts(t *testing.T) {
	t.Parallel()

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("platform route registration panicked — Go 1.22+ ServeMux\n"+
				"detected a pattern overlap. Per ADR 0049 URL-design rule:\n"+
				"  - lookups by non-primary-key use query params (?slug=, ?email=)\n"+
				"    instead of path segments (/by-slug/{slug})\n"+
				"  - tenant-scoped sub-resources use a literal segment after\n"+
				"    {tenantId} (/tenants/{id}/audit/events, not /activity)\n"+
				"Fix the new route, don't relax this gate.\n\n"+
				"panic: %v", r)
		}
	}()

	mux := http.NewServeMux()
	ports.AddRoutes(mux, nil, app.Application{}, stubVerifier{}, stubStampValidator{})
}

// TestArch_ guard against drift between the Platform HTTP route table and
// api/openapi.yaml: per ADR 0050 every /api/v1/platform/* route MUST have a
// matching spec operation and vice versa. Mirror of identity's
// route_spec_test.go, scoped to the /api/v1/platform/ prefix.

// platformCodeRoutesPaths are the files whose mux.Handle patterns this gate reads: the platform group and the
// company-side marketplace and wallet groups (tenant plane, design call 3).
var platformCodeRoutesPaths = []string{"http.go", "marketplace_http.go", "wallet_http.go", "upload_http.go"}

const platformSpecPath = "../../../api/openapi.yaml"

// platformOwnedPrefixes are the prefixes THIS module owns under the shared
// /api/v1/platform/ namespace; identity owns tenants/persons/impersonation/
// stats (covered by its own spec test). Ownership is by sub-resource segment.
// New sub-resource = append here AND add the spec entry; the gate enforces both.
var platformOwnedPrefixes = []string{
	"/api/v1/platform/unverified-contacts",
	"/api/v1/platform/contact-uploads",
	"/api/v1/marketplace/",
	"/api/v1/lead-wallet",
	"/api/v1/platform/lead-credits",
}

// matchesOwnedPrefix reports whether p falls under any platformOwnedPrefixes
// namespace ("/foo" covers "/foo" and "/foo/...").
func matchesOwnedPrefix(p string) bool {
	for _, pref := range platformOwnedPrefixes {
		if p == pref || strings.HasPrefix(p, pref+"/") || strings.HasPrefix(p, pref) {
			return true
		}
	}
	return false
}

type platformRouteKey struct {
	method string
	path   string
}

func (r platformRouteKey) String() string { return r.method + " " + r.path }

// TestArch_RouteHasSpecOperation requires code routes and spec operations
// under /api/v1/platform/* to be the same set.
func TestArch_RouteHasSpecOperation(t *testing.T) {
	t.Parallel()

	var codeRoutes []platformRouteKey
	for _, path := range platformCodeRoutesPaths {
		routes, err := extractPlatformCodeRoutes(path)
		if err != nil {
			t.Fatalf("extract code routes %s: %v", path, err)
		}
		codeRoutes = append(codeRoutes, routes...)
	}
	specRoutes, err := extractPlatformSpecRoutes(platformSpecPath)
	if err != nil {
		t.Fatalf("extract spec routes: %v", err)
	}

	codeSet := make(map[platformRouteKey]struct{}, len(codeRoutes))
	for _, r := range codeRoutes {
		codeSet[r] = struct{}{}
	}
	specSet := make(map[platformRouteKey]struct{}, len(specRoutes))
	for _, r := range specRoutes {
		specSet[r] = struct{}{}
	}

	var codeOrphans, specOrphans []platformRouteKey
	for r := range codeSet {
		if _, ok := specSet[r]; !ok {
			codeOrphans = append(codeOrphans, r)
		}
	}
	for r := range specSet {
		if _, ok := codeSet[r]; !ok {
			specOrphans = append(specOrphans, r)
		}
	}
	slices.SortFunc(codeOrphans, func(a, b platformRouteKey) int { return strings.Compare(a.String(), b.String()) })
	slices.SortFunc(specOrphans, func(a, b platformRouteKey) int { return strings.Compare(a.String(), b.String()) })

	if len(codeOrphans) == 0 && len(specOrphans) == 0 {
		return
	}
	t.Logf("OpenAPI ↔ Platform code-route drift detected (per ADR 0050).")
	t.Logf("Total: %d code routes, %d spec operations under platform-owned prefixes %v",
		len(codeSet), len(specSet), platformOwnedPrefixes)
	for _, r := range codeOrphans {
		t.Errorf("  CODE→ %s — add to api/openapi.yaml or remove the mux.Handle", r)
	}
	for _, r := range specOrphans {
		t.Errorf("  SPEC→ %s — wire in ports.AddRoutes or remove the spec entry", r)
	}
}

func extractPlatformCodeRoutes(path string) ([]platformRouteKey, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var out []platformRouteKey
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel == nil || sel.Sel.Name != "Handle" || len(call.Args) < 1 {
			return true
		}
		lit, ok := call.Args[0].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		raw := strings.Trim(lit.Value, "\"`")
		method, p, found := strings.Cut(raw, " ")
		if !found {
			return true
		}
		if !matchesOwnedPrefix(p) {
			return true
		}
		out = append(out, platformRouteKey{method: method, path: p})
		return true
	})
	return out, nil
}

func extractPlatformSpecRoutes(path string) ([]platformRouteKey, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(absPath) //nolint:gosec // arch-test fixture path
	if err != nil {
		return nil, err
	}
	var spec struct {
		Paths map[string]map[string]any `yaml:"paths"`
	}
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		return nil, err
	}
	verbs := map[string]struct{}{
		"get": {}, "post": {}, "put": {}, "patch": {}, "delete": {},
		"head": {}, "options": {}, "trace": {},
	}
	var out []platformRouteKey
	for specPath, ops := range spec.Paths {
		if !matchesOwnedPrefix(specPath) {
			continue
		}
		for verb := range ops {
			if _, ok := verbs[strings.ToLower(verb)]; !ok {
				continue
			}
			out = append(out, platformRouteKey{
				method: strings.ToUpper(verb),
				path:   specPath,
			})
		}
	}
	return out, nil
}

// Path ids are canonicalised before they reach a command: any spelling
// uuid.Parse accepts comes out lowercase-hyphenated.
func TestPathIDParsers_Canonical(t *testing.T) {
	t.Parallel()
	const canon = "0190a000-0000-7000-8000-0000000000ab"
	tests := []struct {
		name  string
		parse func(w http.ResponseWriter, r *http.Request) (string, bool)
		param string
	}{
		{"id", func(w http.ResponseWriter, r *http.Request) (string, bool) {
			id, ok := ports.ParsePathUUID(w, r, "id", "invalid_id")
			return string(id), ok
		}, "id"},
	}
	for _, tc := range tests {
		for _, in := range []string{canon, strings.ToUpper(canon), "urn:uuid:" + canon, "{" + canon + "}", strings.ReplaceAll(canon, "-", "")} {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
			r.SetPathValue(tc.param, in)
			got, ok := tc.parse(httptest.NewRecorder(), r)
			if !ok || got != canon {
				t.Errorf("%s(%q) = %q, %v; want %q, true", tc.name, in, got, ok, canon)
			}
		}
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		r.SetPathValue(tc.param, "nope")
		rec := httptest.NewRecorder()
		if _, ok := tc.parse(rec, r); ok || rec.Code != http.StatusBadRequest {
			t.Errorf("%s(nope): ok=%v status=%d, want false 400", tc.name, ok, rec.Code)
		}
	}
}

// The canonical form rejects, never trims: a padded id or the nil UUID is a 400.
func TestParsePathUUID_RejectsWhitespaceAndNil(t *testing.T) {
	t.Parallel()
	const canon = "0190a000-0000-7000-8000-0000000000ab"
	for _, in := range []string{" " + canon, canon + " ", canon + "\n", " " + canon, "", "00000000-0000-0000-0000-000000000000"} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		r.SetPathValue("id", in)
		rec := httptest.NewRecorder()
		if got, ok := ports.ParsePathUUID(rec, r, "id", "invalid_id"); ok || rec.Code != http.StatusBadRequest {
			t.Errorf("ports.ParsePathUUID(%q) = %q, %v status %d; want false 400", in, got, ok, rec.Code)
		}
	}
}

// The catalogue and the uploads are platform staff's, each behind its permission; a supply verifier
// may read the tier defaults but not set them.
func TestCatalogueAndUploadRoutes_RefuseWhoMayNot(t *testing.T) {
	t.Parallel()
	routes := []string{
		"GET /api/v1/platform/catalogue/leads", "GET /api/v1/platform/catalogue/leads/{id}",
		"PATCH /api/v1/platform/catalogue/leads/{id}", "POST /api/v1/platform/catalogue/leads/{id}/unlist",
		"POST /api/v1/platform/catalogue/leads/{id}/relist", "POST /api/v1/platform/catalogue/leads/{id}/reverifications",
		"PUT /api/v1/platform/catalogue/tiers/{id}", "GET /api/v1/platform/catalogue/discount-rules",
		"PUT /api/v1/platform/catalogue/discount-rules", "POST /api/v1/platform/unverified-contacts/bulk",
		"GET /api/v1/platform/contact-uploads", "GET /api/v1/platform/contact-uploads/{id}",
		"POST /api/v1/platform/contact-uploads/{id}/approvals",
		"GET /api/v1/platform/unverified-contacts", "POST /api/v1/platform/unverified-contacts",
		"GET /api/v1/platform/unverified-contacts/{id}", "PATCH /api/v1/platform/unverified-contacts/{id}",
		"GET /api/v1/platform/unverified-contacts/{id}/calls", "POST /api/v1/platform/unverified-contacts/{id}/calls",
		"POST /api/v1/platform/unverified-contacts/{id}/verify", "POST /api/v1/platform/unverified-contacts/{id}/reject",
		"POST /api/v1/platform/unverified-contacts/{id}/do-not-contact", "POST /api/v1/platform/unverified-contacts/{id}/do-not-contact/lift",
	}
	supply := permission.IdentityPermissions.PlatformUnverifiedContacts.Manage
	catalogue := permission.IdentityPermissions.PlatformMarketplaceCatalogue.Manage
	for name, tc := range map[string]struct {
		verifier *fakeVerifier
		want     int
		also     string
	}{
		"no token":                  {&fakeVerifier{err: errors.New("bad token")}, http.StatusUnauthorized, "GET /api/v1/platform/catalogue/tiers"},
		"company":                   {&fakeVerifier{claims: tenantClaims([]string{supply, catalogue})}, http.StatusForbidden, "GET /api/v1/platform/catalogue/tiers"},
		"staff without permissions": {&fakeVerifier{claims: platformClaims(nil)}, http.StatusForbidden, "GET /api/v1/platform/catalogue/tiers"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mux := http.NewServeMux()
			ports.AddRoutes(mux, silentLog(), app.Application{}, tc.verifier, alwaysFresh{}) // the catalogue routes included
			ports.AddUploadRoutes(mux, silentLog(), app.Application{}, unlimited{}, tc.verifier, alwaysFresh{})
			for _, route := range append([]string{tc.also}, routes...) {
				method, path, _ := strings.Cut(route, " ")
				rec := doRequest(t, mux, method, strings.ReplaceAll(path, "{id}", ids.NewV7().String()), nil)
				if rec.Code != tc.want {
					t.Errorf("%s = %d, want %d", route, rec.Code, tc.want)
				}
			}
		})
	}

	// each permission opens its own routes only
	for name, tc := range map[string]struct{ holds, method, path string }{
		"verifier sets a tier":      {supply, "PUT", "/api/v1/platform/catalogue/tiers/standard"},
		"catalogue manager uploads": {catalogue, "GET", "/api/v1/platform/contact-uploads"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			v := &fakeVerifier{claims: platformClaims([]string{tc.holds})}
			mux := http.NewServeMux()
			ports.AddCatalogueRoutes(mux, silentLog(), app.Application{}, v, alwaysFresh{})
			ports.AddUploadRoutes(mux, silentLog(), app.Application{}, unlimited{}, v, alwaysFresh{})
			if rec := doRequest(t, mux, tc.method, tc.path, nil); rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403", rec.Code)
			}
		})
	}
}

type unlimited struct{}

func (unlimited) Allow(string) (bool, time.Duration) { return true, 0 }

// Try again on a purchase the account already declined is a 409, not a server error.
func TestHandleRetryPurchase_SettledPurchaseIsConflict(t *testing.T) {
	t.Parallel()

	claims := tenantClaims([]string{permission.IdentityPermissions.Marketplace.Leads.Purchase})
	leads := platformtest.NewFakePlatformLeadRepository()
	outbox := platformtest.NewFakeOutbox()
	now := func() time.Time { return time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC) }

	form, err := buildSampleForm(t)
	if err != nil {
		t.Fatalf("form: %v", err)
	}
	leadID := platformlead.ID(ids.NewV7().String())
	l, err := platformlead.NewFromUnverifiedContact(leadID, unverifiedcontact.ID(ids.NewV7().String()), form,
		unverifiedcontact.MembershipID(ids.NewV7().String()), platformleadtest.Publish(), now())
	if err != nil {
		t.Fatalf("seed lead: %v", err)
	}
	if err := leads.Add(t.Context(), l); err != nil {
		t.Fatalf("seed persist: %v", err)
	}
	bought, err := command.NewRequestPurchaseHandler(leads, platformtest.FakeOwnCustomers{}, now, func() platformlead.PurchaseID { return platformlead.PurchaseID(ids.NewV7().String()) }).
		Handle(t.Context(), command.RequestPurchaseCommand{
			PlatformLeadID: leadID,
			TenantID:       platformlead.TenantID(claims.TenantID),
			MembershipID:   unverifiedcontact.MembershipID(claims.MembershipID),
		})
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if err := command.NewFailPurchaseHandler(leads, now).Handle(t.Context(), command.FailPurchaseCommand{
		PlatformLeadID: leadID, PurchaseID: bought.PurchaseID, Code: "allowance_exhausted",
	}); err != nil {
		t.Fatalf("decline: %v", err)
	}

	mux := wireMux(t, claims, app.Application{
		Commands: app.Commands{RetryPurchase: command.NewRetryPurchaseHandler(platformtest.NewFakeUnitOfWork(leads, outbox), leads, outbox, now)},
		Queries:  app.Queries{GetPurchase: query.NewGetPurchaseHandler(leadPurchaseReader{leads: leads, lead: leadID}, now)},
	})
	rec := doRequest(t, mux, "POST", "/api/v1/marketplace/purchases/"+string(bought.PurchaseID)+"/retry", nil)

	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), ports.ErrCodeNotPending) {
		t.Fatalf("want 409 %s, got %d body=%s", ports.ErrCodeNotPending, rec.Code, rec.Body.String())
	}
}
