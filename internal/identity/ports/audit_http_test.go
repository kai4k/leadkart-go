package ports_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
)

// PBI-08: viewing a company does not grant its audit trail.
func TestRouteAuthz_TenantAuditNeedsItsOwnPermission(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	path := "/api/v1/tenants/" + azTenant + "/audit/events"
	if rec := azServe(t, azClaims(p.Tenants.View), "GET", path, "{}"); rec.Code != http.StatusForbidden {
		t.Errorf("identity.tenants.view only: status %d, want 403", rec.Code)
	}
	for name, c := range map[string][]string{"view_audit": {p.Tenants.ViewAudit}, "tenant.admin": {p.Meta.TenantAdmin}} {
		if rec := azServe(t, azClaims(c...), "GET", path, "{}"); !gatePassed(rec.Code) {
			t.Errorf("%s: status %d, want the gate to pass", name, rec.Code)
		}
	}
}

// tenantFeedSpy records the filter the company feed was read with.
type tenantFeedSpy struct {
	audit.Reader
	got *[]audit.TenantFilter
}

func (s tenantFeedSpy) ListByTenant(_ context.Context, _ uuid.UUID, f audit.TenantFilter, _ time.Time, _ uuid.UUID, _ int32) ([]audit.Entry, *audit.Position, error) {
	*s.got = append(*s.got, f)
	return nil, nil, nil
}

func TestTenantAudit_ActorAndTimeFiltersOnTheWire(t *testing.T) {
	t.Parallel()
	var got []audit.TenantFilter
	a := app.Application{}
	a.Queries.ListAuditEventsByTenant = query.NewListAuditEventsByTenantHandler(tenantFeedSpy{got: &got})
	claims := azClaims(permission.IdentityPermissions.Tenants.ViewAudit)
	path := "/api/v1/tenants/" + azTenant + "/audit/events?"
	for _, bad := range []string{"actor=nope", "from=yesterday", "to=2026-01-01"} {
		rec := azServeApp(t, a, claims, http.MethodGet, path+bad, "")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_filter") || len(got) != 0 {
			t.Errorf("%s: %d %s (reads %d), want 400 invalid_filter and no read", bad, rec.Code, rec.Body.String(), len(got))
		}
	}
	rec := azServeApp(t, a, claims, http.MethodGet, path+"actor="+azOther+"&from=2026-01-01T00:00:00Z&to=2026-01-02T00:00:00Z", "")
	if rec.Code != http.StatusOK || len(got) != 1 {
		t.Fatalf("filtered feed: %d %s (reads %d)", rec.Code, rec.Body.String(), len(got))
	}
	day := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if got[0].ActorMembershipID != uuid.MustParse(azOther) || !got[0].From.Equal(day) || !got[0].To.Equal(day.AddDate(0, 0, 1)) {
		t.Errorf("filter = %+v", got[0])
	}
}

type supportRow struct{ audit.Reader }

func (supportRow) ListByTenant(context.Context, uuid.UUID, audit.TenantFilter, time.Time, uuid.UUID, int32) ([]audit.Entry, *audit.Position, error) {
	operator := uuid.MustParse(azOther)
	return []audit.Entry{{ID: uuid.MustParse(azRole), Action: "user.membership_left", UserID: operator, ActOperatorID: operator, Succeeded: true}}, nil, nil
}

// The company's feed says THAT support acted, never which operator.
func TestTenantAudit_ASupportRowSaysSoAndNamesNobody(t *testing.T) {
	t.Parallel()
	a := app.Application{}
	a.Queries.ListAuditEventsByTenant = query.NewListAuditEventsByTenantHandler(supportRow{})
	rec := azServeApp(t, a, azClaims(permission.IdentityPermissions.Tenants.ViewAudit), http.MethodGet, "/api/v1/tenants/"+azTenant+"/audit/events", "")
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `"changed_by_support":true`) || strings.Contains(body, azOther) {
		t.Errorf("%d %s", rec.Code, body)
	}
}
