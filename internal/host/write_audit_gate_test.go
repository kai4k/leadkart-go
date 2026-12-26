package host_test

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/leadkart/leadkart-go/api"
	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpmw"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

// specWrites are the write operations of api/openapi.yaml ("POST /api/v1/leads"): every method but
// GET and HEAD. TestArch_RouteHasSpecOperation holds the spec and the registered routes equal, so these
// are every write route the API serves.
func specWrites(t *testing.T) []string {
	t.Helper()
	var spec struct {
		Paths map[string]map[string]any `yaml:"paths"` // arch-test:bare-any-generic — the operations are not read
	}
	if err := yaml.Unmarshal(api.OpenAPIYAML, &spec); err != nil {
		t.Fatalf("spec: %v", err)
	}
	var out []string
	for path, ops := range spec.Paths {
		for method := range ops {
			switch m := strings.ToUpper(method); m {
			case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
				out = append(out, m+" "+path)
			}
		}
	}
	slices.Sort(out)
	return out
}

// unauditedWrites sends each write route to h with no session and answers the routes that did not
// leave exactly one write row naming that route pattern. rows hands over the rows written since the
// last call. Each route's path parameters are a UUID.
func unauditedWrites(t *testing.T, h http.Handler, rows func() []audit.Entry, routes []string) []string {
	t.Helper()
	var bad []string
	for _, route := range routes {
		method, pattern, _ := strings.Cut(route, " ")
		path := hosttest.PathParamRE.ReplaceAllString(pattern, "0190a000-0000-7000-8000-0000000000aa")
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader("{}")))
		got := rows()
		if len(got) != 1 {
			bad = append(bad, route+": "+strconv.Itoa(len(got))+" rows")
			continue
		}
		var p struct {
			Route string `json:"route"`
		}
		want := audit.ActionAPIWrite
		if authn.IsExportRoute(route) {
			want = audit.ActionAPIExport // an export is asked for by a write (ADR 0094)
		}
		if json.Unmarshal(got[0].Payload.JSON(), &p) != nil || p.Route != route || got[0].Action != want {
			bad = append(bad, route+": row "+got[0].Action+" "+string(got[0].Payload.JSON()))
		}
	}
	return bad
}

// ADR 0087 fitness function: every write route the API serves passes through the write audit. The
// whole tree main serves (every module, Home, Purchase, the import log and the bulk routes) is built
// as main builds it, and each write operation of the spec, sent with no session, leaves exactly one
// api.write row naming its route pattern: a write route registered outside the audited mux would leave
// none. The listed read-only routes (authn.UnauditedReadOnlyRoutes, ADR 0087 amendment) must leave
// no row instead, and the list may name no route the server does not serve.
func TestWriteAudit_EveryWriteRouteIsAudited(t *testing.T) {
	t.Parallel()
	rows := &hosttest.SyncWriterFake{}
	srv, routes := hosttest.FullAuditedServer(t, rows)
	// the public routes run their handlers, over an identity module with nothing wired: a panic is
	// still a write the audit records (500), and the recover layer of the public chain answers it
	h := httpmw.Recover(hosttest.SilentLogger())(srv)

	writes := specWrites(t)
	if len(writes) < 100 {
		t.Fatalf("the spec lists %d write operations; the scan is broken", len(writes))
	}
	// the named read-only routes (authn.UnauditedReadOnlyRoutes) are the only writes without a row
	exempt := authn.UnauditedReadOnlyRoutes()
	if stale := staleExemptions(writes, exempt); len(stale) > 0 {
		t.Fatalf("read-only exemptions that are no write operation of the spec: %v", stale)
	}
	audited := slices.DeleteFunc(slices.Clone(writes), func(r string) bool { return slices.Contains(exempt, r) })
	if bad := unauditedWrites(t, h, rows.Take, audited); len(bad) > 0 {
		t.Fatalf("%d of %d write routes are not audited exactly once (ADR 0087):\n  %s", len(bad), len(audited), strings.Join(bad, "\n  "))
	}
	for _, route := range exempt {
		if got := unauditedWrites(t, h, rows.Take, []string{route}); !slices.Equal(got, []string{route + ": 0 rows"}) {
			t.Fatalf("the exempted route %s must leave no row, got %v", route, got)
		}
	}
	// review AUD M-7: the routes probed are the live mux's own: each resolves, in the route table main
	// serves, to exactly its pattern (the other way round, every registered write route is in the spec, is
	// TestArch_RouteHasSpecOperation, whose scan refuses a registration it cannot read)
	if bad := unservedWrites(t, host.RouteFunc(routes), writes); len(bad) > 0 {
		t.Fatalf("%d spec write routes are not the live mux's:\n  %s", len(bad), strings.Join(bad, "\n  "))
	}
}

// staleExemptions answers the exempted routes that are no write operation of writes.
func staleExemptions(writes, exempt []string) []string {
	return slices.DeleteFunc(slices.Clone(exempt), func(r string) bool { return slices.Contains(writes, r) })
}

// The negative fixture: an exemption for a route that is gone is named.
func TestWriteAudit_GateNamesAStaleExemption(t *testing.T) {
	t.Parallel()
	got := staleExemptions([]string{"POST /api/v1/kept"}, []string{"POST /api/v1/kept", "POST /api/v1/gone"})
	if !slices.Equal(got, []string{"POST /api/v1/gone"}) {
		t.Fatalf("the gate named %v, want the gone route", got)
	}
}

// The negative fixture: a write route served outside the write audit is named.
func TestWriteAudit_GateNamesAnUnauditedRoute(t *testing.T) {
	t.Parallel()
	rows := &hosttest.SyncWriterFake{}
	outside := http.NewServeMux()
	outside.Handle("POST /api/v1/sneaky/{id}", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) }))
	bad := unauditedWrites(t, outside, rows.Take, []string{"POST /api/v1/sneaky/{id}"})
	if len(bad) != 1 || !strings.HasPrefix(bad[0], "POST /api/v1/sneaky/{id}") {
		t.Fatalf("the gate named %v, want the unaudited route", bad)
	}
}

// mainInstallsTheAudit reports whether the newServer call of src's run function passes withAudit(...).
func mainInstallsTheAudit(t *testing.T, src string) bool {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "Run" || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if id, ok := call.Fun.(*ast.Ident); !ok || id.Name != "NewServer" {
				return true
			}
			for _, arg := range call.Args {
				if c, ok := arg.(*ast.CallExpr); ok {
					if id, ok := c.Fun.(*ast.Ident); ok && id.Name == "WithAudit" {
						found = true
					}
				}
			}
			return true
		})
	}
	return found
}

// ADR 0087 fitness function: the server main runs installs the audit trail (withAudit): the write
// audit is in every tree, and in production it writes rows.
func TestWriteAudit_MainInstallsTheAudit(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("run.go")
	if err != nil {
		t.Fatal(err)
	}
	if !mainInstallsTheAudit(t, string(src)) {
		t.Fatal("run builds newServer without withAudit: the API's writes would leave no rows (ADR 0087)")
	}
	// the negative fixture: the same scan over a run that forgot it
	if mainInstallsTheAudit(t, "package main\nfunc run() { _ = newServer(nil, withHome(h)) }\n") {
		t.Fatal("the scan found withAudit where there is none")
	}
}

// unservedWrites answers the routes that routeOf (the live mux's matching) does not resolve to exactly
// their own pattern. Each route's path parameters are a UUID.
func unservedWrites(t *testing.T, routeOf func(*http.Request) string, routes []string) []string {
	t.Helper()
	var bad []string
	for _, route := range routes {
		method, pattern, _ := strings.Cut(route, " ")
		path := hosttest.PathParamRE.ReplaceAllString(pattern, "0190a000-0000-7000-8000-0000000000aa")
		if got := routeOf(httptest.NewRequestWithContext(t.Context(), method, path, nil)); got != route {
			bad = append(bad, route+": served as "+strconv.Quote(got))
		}
	}
	return bad
}

// The negative fixture: a spec write the live mux does not serve, or serves under another pattern, is
// named.
func TestWriteAudit_GateNamesAWriteTheLiveMuxDoesNotServe(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.Handle("POST /api/v1/things/{id}/{rest...}", http.NotFoundHandler())
	routes := &host.RouteIndex{}
	host.IndexRoutes(routes, mux)
	bad := unservedWrites(t, host.RouteFunc(routes), []string{"POST /api/v1/things/{id}/archive", "DELETE /api/v1/gone/{id}"})
	if len(bad) != 2 {
		t.Fatalf("the gate named %v, want both routes", bad)
	}
}

// Review AUD I-2: main audits the writes the public chain refuses before routing, over the live mux's
// route table: run calls newRefusalAudit and passes withRouteIndex to newServer.
func TestWriteAudit_MainAuditsRefusalsBeforeRouting(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("run.go")
	if err != nil {
		t.Fatal(err)
	}
	if !runCalls(t, string(src), "NewRefusalAudit") || !runCalls(t, string(src), "WithRouteIndex") {
		t.Fatal("run does not audit the writes refused before routing (newRefusalAudit over withRouteIndex)")
	}
	if runCalls(t, "package main\nfunc Run() { _ = NewServer(nil, WithAudit(w)) }\n", "NewRefusalAudit") {
		t.Fatal("the scan found newRefusalAudit where there is none")
	}
}

// runCalls reports whether src's run function calls the function named name.
func runCalls(t *testing.T, src, name string) bool {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "Run" || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == name {
					found = true
				}
			}
			return true
		})
	}
	return found
}
