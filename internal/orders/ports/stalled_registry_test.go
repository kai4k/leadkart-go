package ports_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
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
				if name == "stalled" || name == "stalled_receipts" || name == "reversal_stalled" {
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
	ports.AddRoutes(mux, slog.New(slog.NewTextHandler(discardWriter{}, nil)), app.Application{}, stubVerifier{}, stubStampValidator{}, nil, nil)
	for _, s := range ports.StalledStates {
		method, path, _ := strings.Cut(s.Retry, " ")
		path = strings.NewReplacer("{receiptId}", "r1", "{orderId}", "o1", "{creditNoteId}", "c1").Replace(path)
		req, _ := http.NewRequestWithContext(t.Context(), method, path, nil)
		if _, pattern := mux.Handler(req); pattern != s.Retry {
			t.Errorf("%s: the route %q answers pattern %q", s.Name, s.Retry, pattern)
		}
	}
}

// declaredStallCauses are the values of the StallCause constants of the query package (stall_cause.go), sorted.
func declaredStallCauses(t *testing.T) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "../app/query/stall_cause.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok || vs.Type == nil {
			return true
		}
		if id, ok := vs.Type.(*ast.Ident); !ok || id.Name != "StallCause" {
			return true
		}
		for _, v := range vs.Values {
			if lit, ok := v.(*ast.BasicLit); ok {
				s, _ := strconv.Unquote(lit.Value)
				out = append(out, s)
			}
		}
		return true
	})
	slices.Sort(out)
	return out
}

// stallProblems are what is wrong with a registry of stalled states against the causes the code declares, the test source and the routes: a
// cause with no state, a state of no cause, a state without its Try again route or its end-to-end scenario (keyed by the cause), or a cause
// registered twice.
func stallProblems(states []ports.StalledState, causes []string, src string, isRoute func(string) bool) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range states {
		c := string(s.Cause)
		switch {
		case seen[c]:
			out = append(out, c+": registered twice")
		case !slices.Contains(causes, c):
			out = append(out, c+": a state of no StallCause constant")
		}
		seen[c] = true
		if s.Retry == "" || !isRoute(s.Retry) {
			out = append(out, c+": no registered Try again route")
		}
		if !strings.Contains(src, "// try-again: "+c+"\n") {
			out = append(out, c+": no test of its way out keyed by the cause")
		}
	}
	for _, c := range causes {
		if !seen[c] {
			out = append(out, c+": a StallCause with no state in ports.StalledStates")
		}
	}
	return out
}

// testFiles is the test files of the directories.
func testFiles(t *testing.T, dirs ...string) []string {
	t.Helper()
	var out []string
	for _, d := range dirs {
		m, err := filepath.Glob(filepath.Join(d, "*_test.go"))
		if err != nil || len(m) == 0 {
			t.Fatalf("no tests in %s: %v", d, err)
		}
		out = append(out, m...)
	}
	return out
}

// AC3b fix wave 3 (N6): the registry is keyed by the cause of a stall (query.StallCause), not by the DTO field that shows it, so a new
// cause under a field that already reads stalled still needs its Try again route and its end-to-end scenario.
func TestStalledStates_EveryCauseHasARouteAndATest(t *testing.T) {
	t.Parallel()
	var src []byte
	for _, f := range testFiles(t, "../app/command", "../domain/order") {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src = append(src, b...)
	}
	mux := http.NewServeMux()
	ports.AddRoutes(mux, slog.New(slog.NewTextHandler(discardWriter{}, nil)), app.Application{}, stubVerifier{}, stubStampValidator{}, nil, nil)
	isRoute := func(retry string) bool {
		method, path, _ := strings.Cut(retry, " ")
		path = strings.NewReplacer("{receiptId}", "r1", "{orderId}", "o1", "{creditNoteId}", "c1").Replace(path)
		req, _ := http.NewRequestWithContext(t.Context(), method, path, nil)
		_, pattern := mux.Handler(req)
		return pattern == retry
	}
	if p := stallProblems(ports.StalledStates, declaredStallCauses(t), strings.ReplaceAll(string(src), "\r", ""), isRoute); len(p) > 0 {
		t.Errorf("the stalled states and the causes disagree:\n  %s", strings.Join(p, "\n  "))
	}
}

// The checker refuses each way a cause can lack its way out.
func TestStalledStates_TheCheckNamesWhatIsMissing(t *testing.T) {
	t.Parallel()
	ok := func(string) bool { return true }
	for name, tc := range map[string]struct {
		states []ports.StalledState
		causes []string
		src    string
		route  func(string) bool
		want   string
	}{
		"a new cause under an existing field": {[]ports.StalledState{{Cause: "a", Retry: "POST /a"}}, []string{"a", "b"}, "// try-again: a\n", ok, "b: a StallCause with no state"},
		"a state of no cause":                 {[]ports.StalledState{{Cause: "a", Retry: "POST /a"}, {Cause: "z", Retry: "POST /z"}}, []string{"a"}, "// try-again: a\n// try-again: z\n", ok, "z: a state of no StallCause"},
		"a state without its route":           {[]ports.StalledState{{Cause: "a"}}, []string{"a"}, "// try-again: a\n", ok, "a: no registered Try again route"},
		"a route nobody serves":               {[]ports.StalledState{{Cause: "a", Retry: "POST /a"}}, []string{"a"}, "// try-again: a\n", func(string) bool { return false }, "a: no registered Try again route"},
		"a state without its scenario":        {[]ports.StalledState{{Cause: "a", Retry: "POST /a"}}, []string{"a"}, "// try-again: b\n", ok, "a: no test of its way out"},
		"a cause twice":                       {[]ports.StalledState{{Cause: "a", Retry: "POST /a"}, {Cause: "a", Retry: "POST /a"}}, []string{"a"}, "// try-again: a\n", ok, "a: registered twice"},
	} {
		found := stallProblems(tc.states, tc.causes, tc.src, tc.route)
		if !slices.ContainsFunc(found, func(p string) bool { return strings.Contains(p, tc.want) }) {
			t.Errorf("%s: the check found %v, want one naming %q", name, found, tc.want)
		}
	}
}

// Every read of a stall in the orders module names its cause: SagaStalled is asked only by query.stalled.
func TestStalledStates_NoStallIsAskedWithoutACause(t *testing.T) {
	t.Parallel()
	var bad []string
	err := filepath.WalkDir("..", func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") ||
			strings.HasSuffix(filepath.ToSlash(path), "app/query/stall_cause.go") {
			return err
		}
		src, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		if strings.Contains(string(src), "SagaStalled(") {
			bad = append(bad, filepath.ToSlash(path))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(bad) > 0 {
		t.Errorf("these ask messaging.SagaStalled directly; use query.stalled with a StallCause: %v", bad)
	}
}
