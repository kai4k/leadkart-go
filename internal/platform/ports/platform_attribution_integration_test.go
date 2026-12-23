//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture bounds container startup; per-request
// HTTP uses t.Context() (auto-canceled on test end).

// Operator attribution on platform routes (ADR 0068 "Attribution"): every
// destructive platform operation leaves an outbox row carrying the operator's
// person id and a reason, with or without the X-Tenant-Id header.

package ports_test

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func assertAttributed(t *testing.T, rows [][2]string, operatorID, what string) {
	t.Helper()
	if len(rows) == 0 {
		t.Fatalf("%s: no outbox row written", what)
	}
	for _, r := range rows {
		if r[0] != operatorID || r[1] == "" {
			t.Errorf("%s: act_operator_id=%q act_reason=%q, want operator %s and a reason", what, r[0], r[1], operatorID)
		}
	}
}

// A header-less suspend and a header-scoped deactivation carry the operator.
func TestHTTP_PlatformRoutes_DestructiveWritesCarryOperatorAttribution(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	p := permission.IdentityPermissions

	// arch-test:serial — subtests share one fixture and read the whole outbox.
	t.Run("suspend without header", func(t *testing.T) {
		v := f.RegisterAndLogin(t, "attrsusp")
		opID := "0197c4a0-7000-7000-8000-00000000a001"
		op := hosttest.MintOperatorJWTExact(t, f, opID, []string{p.Tenants.Suspend}, false)
		if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/tenants/"+v.TenantID+"/suspend", op, ports.SuspendTenantRequest{Reason: "attribution test"}); r.Status != http.StatusNoContent { // no tenants.view: committed, no body
			t.Fatalf("suspend: %d %s, want 204", r.Status, r.Body)
		}
		assertAttributed(t, hosttest.OutboxActFor(t, f, "tenant_suspended"), opID, "suspend")
	})

	// arch-test:serial — shares the fixture and the outbox with its siblings.
	t.Run("an existing header-scope claim is kept", func(t *testing.T) {
		v := f.RegisterAndLogin(t, "attrkeep")
		m := f.CreateMember(t, v, "attrkeepm") // a plain member: deactivating an owner needs platform.tenants.ownership
		opID := "0197c4a0-7000-7000-8000-00000000a004"
		op := hosttest.MintOperatorJWTExact(t, f, opID, []string{p.Platform.UsersManage, p.Platform.TenantsView}, false)
		if r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/users/"+m.MembershipID+"/departures", op, ports.MarkUserLeftRequest{Reason: "attribution test"}, hosttest.ScopeHdr(v.TenantID)); r.Status != http.StatusOK {
			t.Fatalf("deactivate via header: %d %s", r.Status, r.Body)
		}
		rows := hosttest.OutboxActFor(t, f, "membership_left")
		found := false
		for _, r := range rows {
			if r[0] == opID {
				found = true
				if r[1] != "tenant-via-header" {
					t.Errorf("act_reason = %q, want the header-scope reason kept", r[1])
				}
			}
		}
		if !found {
			t.Fatal("no attributed deactivate row")
		}
	})
}
