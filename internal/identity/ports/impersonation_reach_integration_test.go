//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// Plan D9 (ADR 0045 "refuse impersonation tokens at endpoints that shouldn't
// accept them") — what an impersonation session can and cannot reach, and who is
// attributed for what it writes.

package ports_test

import (
	"encoding/json"
	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	invports "github.com/leadkart/leadkart-go/internal/inventory/ports"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
	tasksports "github.com/leadkart/leadkart-go/internal/tasks/ports"
)

// An impersonation session is refused on every platform-plane route, on the
// self-service routes that act on "the caller", on tenant registration, the
// lifecycle commands and omni-search, and NOTHING changes; it is
// still allowed on ordinary tenant routes, and dead once the session ends.
func TestHTTP_Impersonation_RefusalList_RefusedWithStateUnchangedAndOrdinaryRoutesOpen(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	fk := faketest.New(t)
	tenantA := f.RegisterAndLogin(t, "impreach")
	operatorTok, sess := f.OpenImpersonation(t, tenantA.TenantID)
	tok := sess.AccessToken
	const someID = "0190a000-0000-7000-8000-0000000000cc"

	// Ordinary tenant routes stay open: a read, a create in two modules.
	for _, path := range []string{"/api/v1/users", "/api/v1/roles", "/api/v1/inventory/products", "/api/v1/auth/me/capabilities", "/api/v1/permission-requests"} {
		if r := f.AuthedJSON(t, http.MethodGet, path, tok, nil); r.Status != http.StatusOK {
			t.Errorf("GET %s under a session: %d %s; want 200", path, r.Status, r.Body)
		}
	}
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", tok, ports.CreateUserRequest{
		Email: fk.Email("created-in-reach"), Password: fk.Password(), FirstName: fk.FirstName(), LastName: fk.LastName(),
	}); r.Status != http.StatusCreated {
		t.Fatalf("create a user under a session: %d %s", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/products", tok, invports.CreateProductRequest{
		SKU: "IMP-001", Name: "Imp Tablet", DosageForm: "tablet", PackSize: "10x10", HSNCode: "30049099", GSTRateID: hosttest.HTTPRate(t, f, tenantA.AccessToken, 500),
	}); r.Status != http.StatusCreated {
		t.Fatalf("create a product under a session: %d %s", r.Status, r.Body)
	}

	// Self-service routes act on the caller: refused.
	f.RequireImpersonationRefused(t, "change password", http.MethodPost, "/api/v1/auth/change-password", tok,
		map[string]string{"current_password": tenantA.Password, "new_password": "Hijacked-Pass-2026!x"})
	f.RequireImpersonationRefused(t, "request an email change", http.MethodPost, "/api/v1/email-change-requests", tok,
		ports.CreateEmailChangeRequestRequest{NewEmail: fk.Email("hijack"), Reason: "reach http"})
	f.RequireImpersonationRefused(t, "cancel an email change", http.MethodPost, "/api/v1/email-change-requests/"+someID+"/cancel", tok, map[string]string{})
	f.RequireImpersonationRefused(t, "approve an email change", http.MethodPost, "/api/v1/email-change-requests/"+someID+"/approve", tok, map[string]string{})
	f.RequireImpersonationRefused(t, "deny an email change", http.MethodPost, "/api/v1/email-change-requests/"+someID+"/deny", tok,
		ports.DenyEmailChangeRequestRequest{DecisionReason: "reach http deny"})
	// Credential administration acts on another person's global sign-in: refused too.
	f.RequireImpersonationRefused(t, "edit a member's email", http.MethodPut, "/api/v1/users/"+someID+"/email", tok,
		ports.ChangeUserEmailRequest{Email: fk.Email("hijack2")})
	f.RequireImpersonationRefused(t, "reset a member's password", http.MethodPost, "/api/v1/users/"+someID+"/password-resets", tok, map[string]string{})
	f.RequireImpersonationRefused(t, "list sessions", http.MethodGet, "/api/v1/auth/sessions", tok, nil)
	f.RequireImpersonationRefused(t, "revoke a session", http.MethodDelete, "/api/v1/auth/sessions/"+someID, tok, nil)
	f.RequireImpersonationRefused(t, "revoke all sessions", http.MethodDelete, "/api/v1/auth/sessions", tok, nil)
	f.RequireImpersonationRefused(t, "own activity", http.MethodGet, "/api/v1/auth/me/activity", tok, nil)
	f.RequireImpersonationRefused(t, "submit a permission request", http.MethodPost, "/api/v1/permission-requests", tok,
		ports.CreatePermissionRequestRequest{Permission: "crm.leads.read", DurationDays: 1, Reason: "reach http"})
	f.RequireImpersonationRefused(t, "approve a request", http.MethodPost, "/api/v1/permission-requests/"+someID+"/approve", tok, map[string]string{})
	f.RequireImpersonationRefused(t, "deny a request", http.MethodPost, "/api/v1/permission-requests/"+someID+"/deny", tok,
		ports.DenyPermissionRequestRequest{DecisionReason: "reach http deny"})
	f.RequireImpersonationRefused(t, "cancel a request", http.MethodPost, "/api/v1/permission-requests/"+someID+"/cancel", tok, map[string]string{})

	// The platform plane: no sub-impersonation, no listing or ending sessions,
	// no stats, no person administration, no marketplace spending.
	f.RequireImpersonationRefused(t, "open another session", http.MethodPost, "/api/v1/platform/impersonation/sessions", tok,
		ports.CreateImpersonationSessionRequest{TargetTenantID: tenantA.TenantID, Reason: "sub-impersonation attempt", DurationMinutes: 30})
	f.RequireImpersonationRefused(t, "list sessions", http.MethodGet, "/api/v1/platform/impersonation/sessions", tok, nil)
	f.RequireImpersonationRefused(t, "end the session", http.MethodDelete, "/api/v1/platform/impersonation/sessions/"+sess.SessionID, tok, nil)
	f.RequireImpersonationRefused(t, "platform stats", http.MethodGet, "/api/v1/platform/stats", tok, nil)
	f.RequireImpersonationRefused(t, "platform tenants", http.MethodGet, "/api/v1/platform/tenants", tok, nil)
	f.RequireImpersonationRefused(t, "platform persons", http.MethodGet, "/api/v1/platform/persons", tok, nil)
	f.RequireImpersonationRefused(t, "marketplace purchase", http.MethodPost, "/api/v1/marketplace/purchases", tok, map[string]string{"lead_id": someID})
	// The two tenant-plane reads (marketplace browse, lead wallet) are NOT refused: they read the
	// supported tenant's own wallet and catalogue under tenant permissions (ADR 0069).
	// Observed against Postgres: both answer 200. The wallet is the SUPPORTED
	// tenant's (the token's tenant), the catalogue is the unfiltered marketplace.
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/lead-wallet", tok, nil); r.Status != http.StatusOK {
		t.Errorf("GET lead-wallet under a session = %d %s; want 200", r.Status, r.Body)
	} else {
		var w platformports.LeadWalletResponse
		if err := json.Unmarshal(r.Body, &w); err != nil || w.TenantID != tenantA.TenantID || w.Mode != "paid" || w.BalancePaisa != 0 {
			t.Errorf("GET lead-wallet under a session = %s; want the supported company's paid, empty wallet (%v)", r.Body, err)
		}
	}
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/marketplace/leads", tok, nil); r.Status != http.StatusOK {
		t.Errorf("GET marketplace/leads under a session = %d %s; want 200", r.Status, r.Body)
	} else {
		// The supported company's own view: nothing to list, and the paid account says why it may not buy.
		var p platformports.BrowseMarketplaceResponse
		if err := json.Unmarshal(r.Body, &p); err != nil || len(p.Items) != 0 || p.HasMore || p.AccountBlock == nil || *p.AccountBlock != "paid_mode_unavailable" {
			t.Errorf("GET marketplace/leads under a session = %s; want no leads and paid_mode_unavailable (%v)", r.Body, err)
		}
	}

	// Tenant-path routes that are platform-anchored.
	f.RequireImpersonationRefused(t, "register a tenant", http.MethodPost, "/api/v1/tenants", tok, map[string]string{})
	f.RequireImpersonationRefused(t, "suspend the tenant", http.MethodPost, "/api/v1/tenants/"+tenantA.TenantID+"/suspend", tok, ports.SuspendTenantRequest{Reason: "reach http suspend"})
	f.RequireImpersonationRefused(t, "omni-search", http.MethodGet, "/api/v1/search?q=impreach", tok, nil)

	// State is unchanged: the password still logs in, the tenant is not suspended
	// or deleted, the owner's refresh session is intact, the session still lives.
	// The owner's session was untouched by the session's attempts (checked before the
	// sign-in below, which, one device per login, replaces it).
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/sessions", tenantA.AccessToken, nil); r.Status != http.StatusOK {
		t.Errorf("the owner's token and sessions must be untouched: %d %s", r.Status, r.Body)
	}
	lr := f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: tenantA.Email, Password: tenantA.Password, DeviceLabel: "http"})
	if lr.Status != http.StatusOK {
		t.Fatalf("the old password must still log in: %d %s", lr.Status, lr.Body)
	}
	var owner ports.LoginResponse
	if err := json.Unmarshal(lr.Body, &owner); err != nil {
		t.Fatal(err)
	}
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/tenants/"+tenantA.TenantID, owner.AccessToken, nil); r.Status != http.StatusOK {
		t.Errorf("the tenant must be untouched: %d %s", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/users", tok, nil); r.Status != http.StatusOK {
		t.Errorf("the session must still be alive after the refused end attempt: %d %s", r.Status, r.Body)
	}
	list := f.AuthedJSON(t, http.MethodGet, "/api/v1/platform/impersonation/sessions", operatorTok, nil)
	if list.Status != http.StatusOK {
		t.Errorf("operator lists sessions: %d %s", list.Status, list.Body)
	}

	// Dead after the session ends: the operator ends it with their own token.
	if end := f.AuthedJSON(t, http.MethodDelete, "/api/v1/platform/impersonation/sessions/"+sess.SessionID, operatorTok, nil); end.Status != http.StatusNoContent {
		t.Fatalf("end session: %d %s", end.Status, end.Body)
	}
	for _, path := range []string{"/api/v1/users", "/api/v1/inventory/products", "/api/v1/auth/me/capabilities"} {
		if r := f.AuthedJSON(t, http.MethodGet, path, tok, nil); r.Status != http.StatusUnauthorized || hosttest.ErrCodeOf(r) != "stale_token" {
			t.Errorf("GET %s after the session ended: %d %s; want 401 stale_token", path, r.Status, r.Body)
		}
	}
	// A refused route answers 401 (dead session), not the refusal, once the session is over.
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/sessions", tok, nil); r.Status != http.StatusUnauthorized {
		t.Errorf("a refused route after the session ended: %d %s; want 401", r.Status, r.Body)
	}
}

// An impersonation session is Admin-equivalent, never owner-level: it cannot make
// anyone a Company Owner, nor take or confer tenant.admin (the authority policy,
// verified through the HTTP surface).
func TestHTTP_Impersonation_CannotChangeTheTenantsOwnership(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tenantA := f.RegisterAndLogin(t, "impown")
	member := f.CreateMember(t, tenantA, "impown-m")
	ownerRole := f.RoleIDByName(t, tenantA.AccessToken, role.SystemRoles.Tenant.CompanyOwner)
	_, sess := f.OpenImpersonation(t, tenantA.TenantID)

	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+member.MembershipID+"/roles", sess.AccessToken, ports.AssignUserRoleRequest{RoleID: ownerRole})
	if r.Status != http.StatusForbidden {
		t.Fatalf("assign Company Owner under a session: %d %s; want 403", r.Status, r.Body)
	}
	r = f.AuthedJSON(t, http.MethodPatch, "/api/v1/users/"+member.MembershipID+"/permission-overrides", sess.AccessToken,
		ports.ReplaceUserPermissionOverridesRequest{Granted: []string{permission.IdentityPermissions.Meta.TenantAdmin}, Revoked: []string{}})
	if r.Status != http.StatusForbidden {
		t.Fatalf("grant tenant.admin under a session: %d %s; want 403", r.Status, r.Body)
	}
	// The owner is untouched.
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/users/"+tenantA.MembershipID, tenantA.AccessToken, nil); r.Status != http.StatusOK {
		t.Fatalf("owner read: %d %s", r.Status, r.Body)
	}
}

// Every write a session makes is attributed to the operator behind it, in every
// module: the act claim travels from the token to the outbox rows (act_operator_id
// and the session's reason). Spot-checked across identity, inventory and tasks.
func TestHTTP_Impersonation_WritesInEveryModuleCarryTheOperator(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	fk := faketest.New(t)
	tenantA := f.RegisterAndLogin(t, "impattr")
	_, sess := f.OpenImpersonation(t, tenantA.TenantID)
	claims, err := f.Issuer.Verify(sess.AccessToken)
	if err != nil || claims.Act == nil {
		t.Fatalf("verify session token: %v", err)
	}
	operatorID := claims.Act.Sub

	// Attribution is judged on the rows THIS session writes: everything in the
	// outbox before the writes (registration) is somebody else's.
	before := len(messagingtest.DrainOutbox(t.Context(), t, f.Pool))
	writes := []struct {
		module, method, path string
		body                 any
		want                 int
	}{
		{"identity", http.MethodPost, "/api/v1/users", ports.CreateUserRequest{
			Email: fk.Email("attributed"), Password: fk.Password(), FirstName: fk.FirstName(), LastName: fk.LastName()}, http.StatusCreated},
		{"inventory", http.MethodPost, "/api/v1/inventory/products", invports.CreateProductRequest{
			SKU: "ATTR-001", Name: "Attributed Tablet", DosageForm: "tablet", PackSize: "10x10", HSNCode: "30049099", GSTRateID: hosttest.HTTPRate(t, f, tenantA.AccessToken, 500)}, http.StatusCreated},
		{"tasks", http.MethodPost, "/api/v1/tasks/work-items", tasksports.CreateWorkItemRequest{
			Type: "follow_up", Title: "Attributed follow-up", AssignedToMembershipID: tenantA.MembershipID, DueAt: time.Now().Add(48 * time.Hour)}, http.StatusCreated},
	}
	for _, w := range writes {
		before := len(messagingtest.DrainOutbox(t.Context(), t, f.Pool))
		if r := f.AuthedJSON(t, w.method, w.path, sess.AccessToken, w.body); r.Status != w.want {
			t.Fatalf("%s write %s %s: %d %s; want %d", w.module, w.method, w.path, r.Status, r.Body, w.want)
		}
		rows := messagingtest.DrainOutbox(t.Context(), t, f.Pool)[before:]
		if len(rows) == 0 {
			t.Errorf("%s write left no outbox row", w.module)
		}
		for _, row := range rows {
			if got := row.Message.Metadata.Get(messaging.HeaderActOperatorID); got != operatorID {
				t.Errorf("%s write: outbox row %s has act_operator_id=%q, want the operator %q",
					w.module, row.Message.Metadata.Get(messaging.HeaderEventType), got, operatorID)
			}
			if row.Message.Metadata.Get(messaging.HeaderActReason) == "" {
				t.Errorf("%s write: outbox row %s has no act_reason", w.module, row.Message.Metadata.Get(messaging.HeaderEventType))
			}
		}
	}
	if len(messagingtest.DrainOutbox(t.Context(), t, f.Pool)) <= before {
		t.Fatal("the session wrote nothing")
	}
}
