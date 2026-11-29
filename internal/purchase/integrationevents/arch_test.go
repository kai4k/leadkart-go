package integrationevents

import (
	"go/build"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// aliasRegex enforces the canonical wire-alias shape: `purchase.{event}.v{N}`.
var aliasRegex = regexp.MustCompile(`^purchase\.[a-z][a-z0-9_-]*\.v\d+$`)

// TestArch_AllRegisteredEventsSatisfyMarker enforces that every registered event is tenant-scoped.
func TestArch_AllRegisteredEventsSatisfyMarker(t *testing.T) {
	t.Parallel()
	if len(all()) == 0 {
		t.Fatal("no events registered — registry init order broken?")
	}
	for _, e := range all() {
		if _, ok := e.(TenantScoped); !ok {
			t.Errorf("%T: must implement TenantScoped", e)
		}
	}
}

// TestArch_AllRegisteredEventsHaveCanonicalAlias asserts every Topic() matches the alias regex and is unique.
func TestArch_AllRegisteredEventsHaveCanonicalAlias(t *testing.T) {
	t.Parallel()
	seen := map[string]string{}
	for _, e := range all() {
		alias := e.Topic()
		typeName := reflect.TypeOf(e).Name()
		if !aliasRegex.MatchString(alias) {
			t.Errorf("%s: alias %q does not match %s", typeName, alias, aliasRegex.String())
		}
		if existing, dup := seen[alias]; dup {
			t.Errorf("alias collision: %q used by both %s and %s", alias, existing, typeName)
		}
		seen[alias] = typeName
	}
}

// TestArch_EveryRecordEndingInVNRegistered enforces that no struct is added without its register() line.
func TestArch_EveryRecordEndingInVNRegistered(t *testing.T) {
	t.Parallel()
	registered := map[string]struct{}{}
	for _, e := range all() {
		registered[reflect.TypeOf(e).Name()] = struct{}{}
	}
	files, err := filepath.Glob(filepath.Join(packageDir(t), "*.go"))
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	versionTyped := regexp.MustCompile(`^type\s+([A-Z]\w*V\d+)\s+struct\b`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(f) //nolint:gosec // arch-test fixture path
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		for line := range strings.SplitSeq(string(raw), "\n") {
			if m := versionTyped.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
				if _, ok := registered[m[1]]; !ok {
					t.Errorf("%s defined but not registered — add `_ = register(%s{})` in %s", m[1], m[1], filepath.Base(f))
				}
			}
		}
	}
}

// TestArch_NoFrameworkImports enforces framework-neutral records: no infrastructure dependencies.
func TestArch_NoFrameworkImports(t *testing.T) {
	t.Parallel()
	pkg, err := build.ImportDir(packageDir(t), build.ImportComment)
	if err != nil {
		t.Fatalf("build.ImportDir: %v", err)
	}
	banned := []string{
		"github.com/ThreeDotsLabs/watermill", "github.com/jackc/pgx", "github.com/redis/go-redis",
		"github.com/dgraph-io/ristretto", "github.com/golang-jwt/jwt", "net/http",
		"github.com/leadkart/leadkart-go/internal/purchase/adapters",
		"github.com/leadkart/leadkart-go/internal/purchase/app",
		"github.com/leadkart/leadkart-go/internal/purchase/ports",
	}
	for _, imp := range pkg.Imports {
		for _, ban := range banned {
			if strings.HasPrefix(imp, ban) {
				t.Errorf("forbidden import %q (matches ban %q) — integrationevents must stay framework-neutral", imp, ban)
			}
		}
	}
}

func packageDir(t *testing.T) string {
	t.Helper()
	_, here, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Dir(here)
}
