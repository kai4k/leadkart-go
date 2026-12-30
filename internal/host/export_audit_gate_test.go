package host_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"
	"gopkg.in/yaml.v3"

	"github.com/leadkart/leadkart-go/api"
	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpmw"
	"github.com/leadkart/leadkart-go/internal/common/objectstore"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	documentsapp "github.com/leadkart/leadkart-go/internal/documents/app"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	peopleapp "github.com/leadkart/leadkart-go/internal/people/app"
)

// specExports are the export operations of api/openapi.yaml: every GET or POST whose path ends
// /export, and the download of a built file.
func specExports(t *testing.T) []string {
	t.Helper()
	var spec struct {
		Paths map[string]map[string]any `yaml:"paths"` // arch-test:bare-any-generic — the operations are not read
	}
	require.NoError(t, yaml.Unmarshal(api.OpenAPIYAML, &spec))
	var out []string
	for path, ops := range spec.Paths {
		if _, ok := ops["get"]; ok && (strings.HasSuffix(path, "/export") || path == "/api/v1/exports/{id}/file") {
			out = append(out, http.MethodGet+" "+path)
		}
		if _, ok := ops["post"]; ok && strings.HasSuffix(path, "/export") {
			out = append(out, http.MethodPost+" "+path)
		}
	}
	slices.Sort(out)
	require.NotEmpty(t, out, "the spec lists no export; the scan is broken")
	return out
}

// exportTreeAsMain is the whole tree main serves, over a database that never connects.
func exportTreeAsMain(t *testing.T, rows *hosttest.SyncWriterFake, verifier authn.Verifier, validator authn.StampValidator) http.Handler {
	t.Helper()
	deps := hosttest.LazyHostDeps(t)
	importing := host.WireImporting(deps)
	srv := host.NewServer(hosttest.SilentLogger(), app.Application{}, host.WirePlatform(deps), importing.Inventory, host.WireCrm(deps), host.WireTasks(deps),
		host.WireDispatch(deps), importing.Orders, host.WireNotifications(deps), host.WireCompanySettings(deps), verifier, validator,
		host.WithAudit(rows, hosttest.SilentLogger(), noop.NewMeterProvider(), time.Now), host.WithRouteIndex(&host.RouteIndex{}),
		host.WithPeople(peopleapp.Application{}), host.WithHome(host.WireHome(deps)), host.WithPurchase(importing.Purchase), host.WithAnalytics(host.WireAnalytics(deps)), host.WithImports(importing.Imports), host.WithBulkImports(hosttest.AllowEveryChunk{}),
		host.WithExports(host.WireExports(deps, objectstore.NewPostgres(deps.Tx), nil)),
		host.WithEmployeeDocuments(host.WireEmployeeDocuments(deps, documentsapp.Application{})))
	return httpmw.Recover(hosttest.SilentLogger())(srv)
}

// unauditedExports sends each export route to h and answers the routes that did not leave exactly one
// api.export row naming that route pattern.
func unauditedExports(t *testing.T, h http.Handler, rows func() []audit.Entry, routes []string) []string {
	t.Helper()
	var bad []string
	for _, route := range routes {
		method, pattern, _ := strings.Cut(route, " ")
		path := hosttest.PathParamRE.ReplaceAllString(pattern, "0190a000-0000-7000-8000-0000000000aa")
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), method, path, nil))
		got := rows()
		if len(got) != 1 {
			bad = append(bad, route+": "+strconv.Itoa(len(got))+" rows")
			continue
		}
		var p struct {
			Route string `json:"route"`
		}
		if json.Unmarshal(got[0].Payload.JSON(), &p) != nil || p.Route != route || got[0].Action != audit.ActionAPIExport {
			bad = append(bad, route+": row "+got[0].Action+" "+got[0].Payload.String())
		}
	}
	return bad
}

// Every file the API can be asked for. A new export joins this list, and its audit and impersonation rows are
// then checked by the tests below.
func TestExportAudit_TheExportsArePinned(t *testing.T) {
	t.Parallel()
	want := []string{"GET /api/v1/exports/{id}/file"}
	for _, list := range []string{
		"orders/reports/gstr-1-returns",
		"orders/reports/gstr-3b-returns",
		"orders/reports/sales-registers",
		"orders/reports/sales-lines",
		"orders/reports/sales-batches",
		"orders/reports/scheduled-drug-sales",
		"orders/reports/collections",
		"orders/reports/receivable-ageings",
		"orders/reports/discounts-write-offs",
		"orders/reports/cheque-bounces",
		"purchase/job-work-returns",
		"orders/orders",
		"orders/receivables",
		"orders/customer-accounts",
		"orders/invoices",
		"orders/quotations",
		"orders/cheques",
		"orders/deposit-slips",
		"orders/receipts",
		"crm/leads",
		"crm/reminders",
		"inventory/products",
		"inventory/batches",
		"purchase/payables",
		"purchase/suppliers",
		"purchase/orders",
		"purchase/goods-receipts",
		"purchase/bills",
		"purchase/debit-notes",
		"purchase/payments",
		"purchase/materials",
		"purchase/job-work-challans",
		"purchase/reports/purchase-registers",
		"purchase/reports/purchase-lines",
		"purchase/reports/itc-summaries", "purchase/reports/msme-outstandings",
		"inventory/reports/stock-summaries",
		"inventory/reports/stock-positions",
		"inventory/reports/near-expiries",
		"dispatch/reports/dispatch-registers",
		"crm/reports/funnels",
		"crm/reports/lost-reasons",
		"crm/reports/lead-ageings",
		"crm/reports/hourly-calls",
		"analytics/reports/follow-up-compliances", "analytics/reports/rep-activities",
		"analytics/reports/lead-source-rois", "analytics/reports/marketplace-rois",
		"people/daily-reports",
	} {
		want = append(want, http.MethodPost+" /api/v1/"+list+"/export")
	}

	want = append(want, http.MethodPost+" /api/v1/users/{userId}/documents/{documentId}/export")

	require.ElementsMatch(t, want, specExports(t))
}

// ADR 0092 fitness function: every export route the API serves leaves one api.export row.
func TestExportAudit_EveryExportRouteIsAudited(t *testing.T) {
	t.Parallel()
	rows := &hosttest.SyncWriterFake{}
	h := exportTreeAsMain(t, rows, hosttest.NoVerifier{}, hosttest.NoStamp{})

	require.Empty(t, unauditedExports(t, h, rows.Take, specExports(t)))
}

// The negative fixture: an export served outside the write audit is named.
func TestExportAudit_GateNamesAnUnauditedExport(t *testing.T) {
	t.Parallel()
	rows := &hosttest.SyncWriterFake{}
	outside := http.NewServeMux()
	outside.Handle("GET /api/v1/sneaky/export", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

	bad := unauditedExports(t, outside, rows.Take, []string{"GET /api/v1/sneaky/export"})

	require.Len(t, bad, 1)
	require.Contains(t, bad[0], "GET /api/v1/sneaky/export")
}

// liveSessions vouches for the impersonation session too, so the refusal under test is the route's.
type liveSessions struct{ hosttest.FreshStamps }

func (liveSessions) IsSessionLive(context.Context, string, string, tenancy.ID) (bool, error) {
	return true, nil
}

func (liveSessions) EndSession(context.Context, string, string) {}

// ADR 0092: a support session downloads no file, and the attempt is recorded.
func TestExportAudit_ImpersonationIsRefusedAndRecorded(t *testing.T) {
	t.Parallel()
	c := hosttest.ChainClaims(uuid.NewString(), uuid.NewString())
	c.SecurityStamp, c.FamilyID = uuid.NewString(), uuid.NewString()
	c.Act = &jwt.ActClaim{Sub: c.Subject, SessionID: c.FamilyID, Reason: "support ticket"}
	rows := &hosttest.SyncWriterFake{}
	h := exportTreeAsMain(t, rows, hosttest.ClaimsVerifier{C: c}, liveSessions{})

	for _, route := range specExports(t) {
		method, pattern, _ := strings.Cut(route, " ")
		req := httptest.NewRequestWithContext(t.Context(), method, hosttest.PathParamRE.ReplaceAllString(pattern, uuid.NewString()), nil)
		req.Header.Set("Authorization", "Bearer t")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusForbidden, rec.Code, "%s: %s", route, rec.Body.String())
		require.Contains(t, rec.Body.String(), "impersonation_not_allowed", route)
		got := rows.Take()
		require.Len(t, got, 1, route)
		require.Equal(t, audit.ActionAPIExport, got[0].Action, route)
		require.False(t, got[0].Succeeded, route)
	}
}
