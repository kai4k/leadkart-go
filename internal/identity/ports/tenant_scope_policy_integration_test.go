//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture bounds container startup; per-request
// HTTP uses t.Context() (auto-canceled on test end).

// X-Tenant-Id scope policy, second round (ADR 0068 D7): scoped writes are
// read-only by default, the notifications inbox ignores the header, the path
// wins on /tenants/{id} routes (also against a suspended tenant), and path-only
// operator writes are attributed like header-scoped ones.

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	invports "github.com/leadkart/leadkart-go/internal/inventory/ports"
	nports "github.com/leadkart/leadkart-go/internal/notifications/ports"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// A foreign-tenant header turns every non-identity write into 403
// tenant_scope_read_only, for a super user and for a non-super operator, so
// the operator's platform-tenant membership id can never be stamped into
// another tenant's rows. Identity writes the operator scope tree uses stay
// writable.
func TestHTTP_TenantScope_ForeignWritesReadOnlyByDefault(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	a := f.RegisterAndLogin(t, "rowrite")
	p := permission.IdentityPermissions
	super := f.MintPlatformTokenWith(t, nil, true)
	nonSuper := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsView, p.Platform.UsersView, p.Platform.UsersManage}, false)

	for name, tok := range map[string]string{"super user": super, "non-super operator": nonSuper} {
		q := f.DoWithHeaders(t, http.MethodPost, "/api/v1/orders/quotations", tok, ordersports.CreateQuotationRequest{
			CustomerLeadID: uuid.NewString(), Items: []ordersports.QuotationLineRequest{{ProductID: uuid.NewString(), Quantity: 1}}, Note: "must not be written",
		}, hosttest.ScopeHdr(a.TenantID))
		if q.Status != http.StatusForbidden || hosttest.DecodeErrorCode(t, q.Body) != "tenant_scope_read_only" {
			t.Errorf("%s: orders write under scope: %d %s, want 403 tenant_scope_read_only", name, q.Status, q.Body)
		}
		pr := f.DoWithHeaders(t, http.MethodPost, "/api/v1/inventory/products", tok, invports.CreateProductRequest{
			SKU: "RO-001", Name: "Read Only", DosageForm: "tablet", PackSize: "10x10", HSNCode: "30049099", GSTRateID: "00000000-0000-4000-8000-000000000001",
		}, hosttest.ScopeHdr(a.TenantID))
		if pr.Status != http.StatusForbidden || hosttest.DecodeErrorCode(t, pr.Body) != "tenant_scope_read_only" {
			t.Errorf("%s: inventory write under scope: %d %s, want 403 tenant_scope_read_only", name, pr.Status, pr.Body)
		}
	}
	lr := f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/products", a.AccessToken, nil)
	var products invports.ListProductsResponse
	if err := json.Unmarshal(lr.Body, &products); err != nil || lr.Status != http.StatusOK || len(products.Items) != 0 {
		t.Errorf("tenant A must hold no products: %d %s", lr.Status, lr.Body)
	}
	role := f.DoWithHeaders(t, http.MethodPost, "/api/v1/roles", super, ports.CreateRoleRequest{Name: "Writable Under Scope", HierarchyLevel: 50}, hosttest.ScopeHdr(a.TenantID))
	if role.Status != http.StatusCreated {
		t.Errorf("super user role create under scope: %d %s", role.Status, role.Body)
	}
}

// The notifications inbox is the caller's own: the header is ignored there, so
// an operator reads its own inbox instead of a 403 evaluated in the scoped tenant.
func TestHTTP_TenantScope_NotificationsIgnoreHeader(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	b := f.RegisterAndLogin(t, "notifscope")
	p := permission.IdentityPermissions
	op := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsView, p.Notifications.Inbox.Read}, false)

	// Tenant B's admin has one notification. Control: B's admin sees it. The
	// operator, with any header (including B's own id), sees only its own inbox.
	f.SeedNotification(t, b.TenantID, b.MembershipID, "Tenant B admin only")
	own := f.AuthedJSON(t, http.MethodGet, "/api/v1/notifications", b.AccessToken, nil)
	var ownList nports.ListNotificationsResponse
	if err := json.Unmarshal(own.Body, &ownList); err != nil || own.Status != http.StatusOK || len(ownList.Items) != 1 {
		t.Fatalf("control: tenant B admin inbox %d %s, want exactly the seeded notification", own.Status, own.Body)
	}
	for _, hdr := range []string{b.TenantID, hosttest.UnknownTenantID, "not-a-uuid"} {
		r := f.DoWithHeaders(t, http.MethodGet, "/api/v1/notifications", op, nil, hosttest.ScopeHdr(hdr))
		if r.Status != http.StatusOK {
			t.Errorf("notifications with header %q: %d %s, want 200 (header ignored)", hdr, r.Status, r.Body)
			continue
		}
		var list nports.ListNotificationsResponse
		if err := json.Unmarshal(r.Body, &list); err != nil {
			t.Fatalf("decode inbox: %v", err)
		}
		if len(list.Items) != 0 {
			t.Errorf("notifications with header %q: operator sees %d item(s) from the scoped tenant, want its own (empty) inbox: %s", hdr, len(list.Items), r.Body)
		}
	}
}

// PATCH /tenants/{id}/... on a suspended tenant: the path is authoritative, so
// the write behaves the same with and without a matching header.
func TestHTTP_TenantScope_PathWriteOnSuspendedTenantIgnoresHeaderState(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	b := f.RegisterAndLogin(t, "pathsusp")
	p := permission.IdentityPermissions
	op := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsView, p.Platform.TenantsManage, p.Tenants.Suspend}, false)
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/tenants/"+b.TenantID+"/suspend", op, ports.SuspendTenantRequest{Reason: "path write test"}); r.Status >= 300 {
		t.Fatalf("suspend: %d %s", r.Status, r.Body)
	}
	body := ports.UpdateTenantProfileRequest{LegalName: "Renamed Pharma Pvt Ltd", DisplayName: "Renamed"}
	without := f.DoWithHeaders(t, http.MethodPatch, "/api/v1/tenants/"+b.TenantID+"/profile", op, body, nil)
	with := f.DoWithHeaders(t, http.MethodPatch, "/api/v1/tenants/"+b.TenantID+"/profile", op, body, hosttest.ScopeHdr(b.TenantID))
	if without.Status < 200 || without.Status > 299 {
		t.Errorf("suspended tenant path write without header: %d %s, want 2xx", without.Status, without.Body)
	}
	if with.Status < 200 || with.Status > 299 {
		t.Errorf("suspended tenant path write with matching header: %d %s, want 2xx (not tenant_not_active)", with.Status, with.Body)
	}
}

// An anchored operator writing to tenant B through the PATH alone (no header)
// leaves the same durable attribution as a header-scoped write.
func TestHTTP_TenantScope_PathOnlyWriteCarriesOperatorAttribution(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	b := f.RegisterAndLogin(t, "pathattr")
	operatorID := ids.NewV7().String()
	p := permission.IdentityPermissions
	op := hosttest.MintOperatorJWTExact(t, f, operatorID, []string{p.Platform.TenantsView, p.Platform.TenantsManage}, false)

	r := f.AuthedJSON(t, http.MethodPatch, "/api/v1/tenants/"+b.TenantID+"/profile", op, ports.UpdateTenantProfileRequest{LegalName: "Path Written Pvt Ltd", DisplayName: "Path Written"})
	if r.Status >= 300 {
		t.Fatalf("path-only profile update: %d %s", r.Status, r.Body)
	}
	found := false
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, f.Pool) {
		if row.Message.Metadata.Get(messaging.HeaderTenantID) != b.TenantID || row.Message.Metadata.Get(messaging.HeaderActOperatorID) == "" {
			continue
		}
		found = true
		if got := row.Message.Metadata.Get(messaging.HeaderActOperatorID); got != operatorID {
			t.Errorf("act_operator_id = %s, want %s", got, operatorID)
		}
		if got := row.Message.Metadata.Get(messaging.HeaderActReason); got == "" {
			t.Error("act_reason must be set")
		}
	}
	if !found {
		t.Fatal("a path-only operator write into another tenant must leave an attributed outbox row")
	}
}

// A non-super operator sending an unknown tenant on a MUTATING ignored route
// (tenant registration) is neither blocked nor validated by the header.
func TestHTTP_TenantScope_IgnoredRouteWriteWithNonSuperOperator(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	p := permission.IdentityPermissions
	op := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsCreate}, false)
	r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/tenants", op, ports.RegisterTenantRequest{
		Slug: "ign-write-ok", LegalName: "Ignored Header Pvt Ltd", DisplayName: "Ignored Header",
		AdminEmail: "admin@ign-write.test", AdminPassword: "Correct-Horse-Battery-9!", AdminFirstName: "Ign", AdminLastName: "Header",
	}, hosttest.ScopeHdr(hosttest.UnknownTenantID))
	if r.Status != http.StatusCreated {
		t.Errorf("non-super operator tenant registration with an unknown header: %d %s, want 201", r.Status, r.Body)
	}
}

// Permission requests reject the header on submit, list and cancel as well.
func TestHTTP_TenantScope_PermissionRequestSubmitListCancelRejectScope(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	b := f.RegisterAndLogin(t, "prscope")
	memberToken, reqID, _ := f.PendingRequestIn(t, b, "prmember")
	p := permission.IdentityPermissions
	op := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsView}, false)
	for _, rt := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPost, "/api/v1/permission-requests", ports.CreatePermissionRequestRequest{Permission: p.Users.View, Reason: "needs admin access for the quarter"}},
		{http.MethodGet, "/api/v1/permission-requests", nil},
		{http.MethodPost, "/api/v1/permission-requests/" + reqID + "/cancel", nil},
	} {
		r := f.DoWithHeaders(t, rt.method, rt.path, op, rt.body, hosttest.ScopeHdr(b.TenantID))
		if r.Status != http.StatusForbidden || hosttest.DecodeErrorCode(t, r.Body) != "tenant_scope_not_supported" {
			t.Errorf("%s %s under scope: %d %s, want 403 tenant_scope_not_supported", rt.method, rt.path, r.Status, r.Body)
		}
	}
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/permission-requests/"+reqID+"/cancel", memberToken, nil); r.Status >= 300 {
		t.Errorf("requester cancel after refused operator attempts: %d %s", r.Status, r.Body)
	}
}
