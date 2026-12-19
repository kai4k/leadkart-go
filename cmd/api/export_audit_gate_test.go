package main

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
	"github.com/leadkart/leadkart-go/internal/common/httpmw"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/impersonation"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// specExports are the export operations of api/openapi.yaml: every GET whose path ends /export.
func specExports(t *testing.T) []string {
	t.Helper()
	var spec struct {
		Paths map[string]map[string]any `yaml:"paths"` // arch-test:bare-any-generic — the operations are not read
	}
	require.NoError(t, yaml.Unmarshal(api.OpenAPIYAML, &spec))
	var out []string
	for path, ops := range spec.Paths {
		if _, ok := ops["get"]; ok && strings.HasSuffix(path, "/export") {
			out = append(out, http.MethodGet+" "+path)
		}
	}
	slices.Sort(out)
	require.NotEmpty(t, out, "the spec lists no export; the scan is broken")
	return out
}

// exportTreeAsMain is the whole tree main serves, over a database that never connects.
func exportTreeAsMain(t *testing.T, rows *syncWriterFake, verifier authn.Verifier, validator authn.StampValidator) http.Handler {
	t.Helper()
	deps := lazyHostDeps(t)
	importing := wireImporting(deps)
	srv := newServer(silentLogger(), app.Application{}, wirePlatform(deps), importing.Inventory, wireCrm(deps), wireTasks(deps),
		wireDispatch(deps), importing.Orders, wireNotifications(deps), wireCompanySettings(deps), verifier, validator,
		withAudit(rows, silentLogger(), noop.NewMeterProvider(), time.Now), withRouteIndex(&routeIndex{}),
		withHome(wireHome(deps)), withPurchase(importing.Purchase), withImports(importing.Imports), withBulkImports(allowEveryChunk{}))
	return httpmw.Recover(silentLogger())(srv)
}

// unauditedExports sends each export route to h and answers the routes that did not leave exactly one
// api.export row naming that route pattern.
func unauditedExports(t *testing.T, h http.Handler, rows func() []audit.Entry, routes []string) []string {
	t.Helper()
	var bad []string
	for _, route := range routes {
		method, pattern, _ := strings.Cut(route, " ")
		path := pathParamRE.ReplaceAllString(pattern, "0190a000-0000-7000-8000-0000000000aa")
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), method, path, nil))
		got := rows()
		if len(got) != 1 {
			bad = append(bad, route+": "+strconv.Itoa(len(got))+" rows")
			continue
		}
		var p struct {
			Route string `json:"route"`
		}
		if json.Unmarshal(got[0].Payload, &p) != nil || p.Route != route || got[0].Action != audit.ActionAPIExport {
			bad = append(bad, route+": row "+got[0].Action+" "+string(got[0].Payload))
		}
	}
	return bad
}

// ADR 0092 fitness function: every export route the API serves leaves one api.export row.
func TestExportAudit_EveryExportRouteIsAudited(t *testing.T) {
	t.Parallel()
	rows := &syncWriterFake{}
	h := exportTreeAsMain(t, rows, noVerifier{}, noStamp{})

	require.Empty(t, unauditedExports(t, h, rows.take, specExports(t)))
}

// The negative fixture: an export served outside the write audit is named.
func TestExportAudit_GateNamesAnUnauditedExport(t *testing.T) {
	t.Parallel()
	rows := &syncWriterFake{}
	outside := http.NewServeMux()
	outside.Handle("GET /api/v1/sneaky/export", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

	bad := unauditedExports(t, outside, rows.take, []string{"GET /api/v1/sneaky/export"})

	require.Len(t, bad, 1)
	require.Contains(t, bad[0], "GET /api/v1/sneaky/export")
}

// liveSessions vouches for the impersonation session too, so the refusal under test is the route's.
type liveSessions struct{ freshStamps }

func (liveSessions) IsSessionLive(context.Context, string, string, tenant.ID) (bool, error) {
	return true, nil
}

func (liveSessions) EndSession(context.Context, string, impersonation.EndReason) {}

// ADR 0092: a support session downloads no file, and the attempt is recorded.
func TestExportAudit_ImpersonationIsRefusedAndRecorded(t *testing.T) {
	t.Parallel()
	c := chainClaims(uuid.NewString(), uuid.NewString())
	c.SecurityStamp, c.FamilyID = uuid.NewString(), uuid.NewString()
	c.Act = &jwt.ActClaim{Sub: c.Subject, SessionID: c.FamilyID, Reason: "support ticket"}
	rows := &syncWriterFake{}
	h := exportTreeAsMain(t, rows, claimsVerifier{c}, liveSessions{})

	for _, route := range specExports(t) {
		method, pattern, _ := strings.Cut(route, " ")
		req := httptest.NewRequestWithContext(t.Context(), method, pathParamRE.ReplaceAllString(pattern, uuid.NewString()), nil)
		req.Header.Set("Authorization", "Bearer t")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusForbidden, rec.Code, "%s: %s", route, rec.Body.String())
		require.Contains(t, rec.Body.String(), "impersonation_not_allowed", route)
		got := rows.take()
		require.Len(t, got, 1, route)
		require.Equal(t, audit.ActionAPIExport, got[0].Action, route)
		require.False(t, got[0].Succeeded, route)
	}
}
