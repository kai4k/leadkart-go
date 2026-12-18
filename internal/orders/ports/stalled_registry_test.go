package ports_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/ports"
)

// stalledProducers are the DTO fields of the package that read as a stall (a json name of stalled or stalled_receipts),
// as "Type.Field", sorted.
func stalledProducers(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), e.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			ts, ok := n.(*ast.TypeSpec)
			if !ok {
				return true
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok {
				return true
			}
			for _, fld := range st.Fields.List {
				if fld.Tag == nil || len(fld.Names) == 0 {
					continue
				}
				name, _, _ := strings.Cut(reflect.StructTag(strings.Trim(fld.Tag.Value, "`")).Get("json"), ",")
				if name == "stalled" || name == "stalled_receipts" {
					out = append(out, ts.Name.Name+"."+fld.Names[0].Name)
				}
			}
			return true
		})
	}
	slices.Sort(out)
	return out
}

// AC3b fix wave 2 (F2): every field of the order and receipt reads that says stalled belongs to a state of
// [ports.StalledStates], so the person has a way out of it; a producer added without a state fails here, and so does a
// state that names a field that is not there.
func TestStalledStates_EveryProducerHasAState(t *testing.T) {
	t.Parallel()
	registered := map[string]bool{}
	for _, s := range ports.StalledStates {
		if s.Name == "" || len(s.Producers) == 0 || s.Retry == "" {
			t.Errorf("state %+v: a name, its producers and its retry are required", s)
		}
		for _, p := range s.Producers {
			registered[p] = true
		}
	}
	found := stalledProducers(t)
	for _, p := range found {
		if !registered[p] {
			t.Errorf("%s reads stalled but no state of ports.StalledStates names it: add its Try again", p)
		}
	}
	for p := range registered {
		if !slices.Contains(found, p) {
			t.Errorf("ports.StalledStates names %s, which is no stalled field of the DTOs", p)
		}
	}
}

// Every state's retry is a registered route.
func TestStalledStates_EveryRetryIsARoute(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	ports.AddRoutes(mux, slog.New(slog.NewTextHandler(discardWriter{}, nil)), app.Application{}, stubVerifier{}, stubStampValidator{})
	for _, s := range ports.StalledStates {
		method, path, _ := strings.Cut(s.Retry, " ")
		path = strings.NewReplacer("{receiptId}", "r1", "{orderId}", "o1").Replace(path)
		req, _ := http.NewRequestWithContext(t.Context(), method, path, nil)
		if _, pattern := mux.Handler(req); pattern != s.Retry {
			t.Errorf("%s: the route %q answers pattern %q", s.Name, s.Retry, pattern)
		}
	}
}
