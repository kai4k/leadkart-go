package host_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/bulkimporthttp"
	companysettingsapp "github.com/leadkart/leadkart-go/internal/companysettings/app"
	dispatchapp "github.com/leadkart/leadkart-go/internal/dispatch/app"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	notificationsapp "github.com/leadkart/leadkart-go/internal/notifications/app"
	platformapp "github.com/leadkart/leadkart-go/internal/platform/app"
	tasksapp "github.com/leadkart/leadkart-go/internal/tasks/app"
)

// Every module's repositories join one transactor over the one pool the host hands them.
func TestNewHostDeps_OneTransactorOverThePool(t *testing.T) {
	t.Parallel()
	d := hosttest.LazyHostDeps(t)
	if d.Tx == nil || d.Pool == nil || d.Tx.Pool() != d.Pool {
		t.Fatal("the host's transactor is not built over the pool it hands the modules")
	}
	if d.Now == nil {
		t.Fatal("newHostDeps dropped the clock")
	}
}

// bulkPatternRE is a bulk import route as a module's ports register it.
var bulkPatternRE = regexp.MustCompile(`^POST (/api/v1/\S+/bulk)$`)

// The oversize answer's routes (bulkRoutes) are exactly the bulk routes the modules serve, each kind
// once (design 2026-12-12 §4.9; review l0): every "POST …/bulk" pattern a module's ports register is
// one of them, and newServer serves every one of them. A new kind edits only its own module.
func TestBulkRoutes_AreExactlyTheRoutesTheModulesServe(t *testing.T) {
	t.Parallel()
	kinds := map[bulkimport.Kind]bool{}
	for _, r := range host.BulkRoutes() {
		if kinds[r.Kind] {
			t.Fatalf("kind %s has two bulk routes", r.Kind)
		}
		kinds[r.Kind] = true
	}
	declared := bulkimporthttp.Paths(host.BulkRoutes())
	slices.Sort(declared)

	registered := registeredBulkPaths(t, "..")
	if !slices.Equal(registered, declared) {
		t.Fatalf("bulk patterns the ports register = %v, bulkRoutes() = %v: a module's BulkRoutes and its mux disagree", registered, declared)
	}

	apps := host.WireImporting(hosttest.LazyHostDeps(t))
	srv := host.NewServer(hosttest.SilentLogger(), app.Application{}, platformapp.Application{}, apps.Inventory, host.WireCrm(hosttest.LazyHostDeps(t)), tasksapp.Application{},
		dispatchapp.Application{}, apps.Orders, notificationsapp.Application{}, companysettingsapp.Application{}, hosttest.NoVerifier{}, hosttest.NoStamp{},
		host.WithPurchase(apps.Purchase), host.WithBulkImports(hosttest.AllowEveryChunk{}))
	for _, path := range declared {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("POST %s (no session) = %d, want 401 from its served route", path, rec.Code)
		}
	}
}

// registeredBulkPaths are the paths of every `<mux>.Handle("POST /api/v1/…/bulk", …)` in the modules'
// ports (tests excluded), sorted.
func registeredBulkPaths(t *testing.T, internalDir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(internalDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") ||
			filepath.Base(filepath.Dir(path)) != "ports" {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); !ok || sel.Sel.Name != "Handle" {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			if s, err := strconv.Unquote(lit.Value); err == nil {
				if m := bulkPatternRE.FindStringSubmatch(s); m != nil {
					out = append(out, m[1])
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}
