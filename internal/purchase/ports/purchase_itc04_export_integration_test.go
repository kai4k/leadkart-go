//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses context.WithTimeout(90s)
// internally; every request uses t.Context().
//
// arch-test:no-synctest — the proofs run the real routes against a real Postgres; virtual time cannot
// model that.

// The ITC-04 file is an audited export (ADR 0092): every request to it leaves one api.export row, and
// the permission, the operator scope and an impersonation session each refuse it.

package ports_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

const (
	itc04File  = hosttest.PurchaseBase + "/job-work-returns/export"
	itc04Route = "GET " + itc04File
)

func itc04Query() string {
	today := hosttest.PurchaseToday()
	return "?from=" + today + "&to=" + today + "&table=5A"
}

// oneExportRow is the single audit row the route left.
func oneExportRow(t *testing.T, r hosttest.PurchaseRig) hosttest.WriteAuditRow {
	t.Helper()
	rows := hosttest.WriteAuditRows(t, r.F.Pool, itc04Route, "", "")
	if len(rows) != 1 || rows[0].Action != audit.ActionAPIExport {
		t.Fatalf("audit rows = %+v, want one api.export", rows)
	}
	return rows[0]
}

func TestHTTP_ITC04Export_LeavesOneExportRow(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)

	got := r.F.AuthedJSON(t, http.MethodGet, itc04File+itc04Query(), r.Tok, nil)

	if got.Status != http.StatusOK || !strings.HasPrefix(got.Header.Get("Content-Type"), "text/csv") {
		t.Fatalf("export: %d %q %s", got.Status, got.Header.Get("Content-Type"), got.Body)
	}
	row := oneExportRow(t, r)
	keys := make([]string, 0, len(row.Payload.Params))
	for k := range row.Payload.Params {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if !row.Succeeded || row.Payload.Format != "csv" || row.Payload.Rows == nil || *row.Payload.Rows != 0 ||
		!slices.Equal(keys, []string{"from", "table", "to"}) || row.Payload.Params["table"] != "5A" {
		t.Errorf("export row = %+v", row)
	}
}

func TestHTTP_ITC04Export_ASearchTextIsNeverRecorded(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	const phone = "9876543210"

	r.F.AuthedJSON(t, http.MethodGet, itc04File+itc04Query()+"&q="+phone, r.Tok, nil)

	row := oneExportRow(t, r)
	if _, ok := row.Payload.Params["q"]; ok {
		t.Errorf("export row kept q: %+v", row.Payload.Params)
	}
	for k, v := range row.Payload.Params {
		if strings.Contains(v, phone) {
			t.Errorf("export row kept the search text in %q", k)
		}
	}
}

func TestHTTP_ITC04Export_NeedsTheExportPermission(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	_, executive := r.Persona(t, "purchexec", role.SystemRoles.Tenant.PurchaseExecutive)

	got := r.F.AuthedJSON(t, http.MethodGet, itc04File+itc04Query(), executive, nil)

	if got.Status != http.StatusForbidden {
		t.Fatalf("export without the permission: %d %s", got.Status, got.Body)
	}
	if row := oneExportRow(t, r); row.Succeeded || row.Payload.Rows != nil {
		t.Errorf("refused row = %+v", row)
	}
}

func TestHTTP_ITC04Export_RefusedInsideOperatorScope(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	operator := hosttest.MintOperatorJWT(t, r.F, "", nil, true)

	got := r.F.DoWithHeaders(t, http.MethodGet, itc04File+itc04Query(), operator, nil,
		map[string]string{"X-Tenant-Id": r.Reg.TenantID, "X-Tenant-Scope-Reason": hosttest.ScopeReason})

	if got.Status != http.StatusForbidden || hosttest.ErrCodeOf(got) != "tenant_scope_not_supported" {
		t.Fatalf("export under operator scope: %d %s", got.Status, got.Body)
	}
	if row := oneExportRow(t, r); row.Succeeded {
		t.Errorf("refused row = %+v", row)
	}
}

func TestHTTP_ITC04Export_RefusedToImpersonation(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	_, session := r.F.OpenImpersonation(t, r.Reg.TenantID)

	r.F.RequireImpersonationRefused(t, "ITC-04 export", http.MethodGet, itc04File+itc04Query(), session.AccessToken, nil)

	if row := oneExportRow(t, r); row.Succeeded || row.ActOperatorID == "" {
		t.Errorf("refused row = %+v", row)
	}
}
