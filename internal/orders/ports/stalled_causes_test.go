package ports_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/ports"
)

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

// stallProblems are what is wrong with a registry of stalled states against the causes the code declares, the e2e source and the routes: a
// cause with no state, a state of no cause, a state without its Try again route or its end-to-end scenario (keyed by the cause), or a cause
// registered twice.
func stallProblems(states []ports.StalledState, causes []string, e2e string, isRoute func(string) bool) []string {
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
		if !strings.Contains(e2e, "\""+c+"\": {") {
			out = append(out, c+": no end-to-end scenario keyed by the cause")
		}
	}
	for _, c := range causes {
		if !seen[c] {
			out = append(out, c+": a StallCause with no state in ports.StalledStates")
		}
	}
	return out
}

// AC3b fix wave 3 (N6): the registry is keyed by the cause of a stall (query.StallCause), not by the DTO field that shows it, so a new
// cause under a field that already reads stalled still needs its Try again route and its end-to-end scenario.
func TestStalledStates_EveryCauseHasARouteAndAScenario(t *testing.T) {
	t.Parallel()
	e2e, err := os.ReadFile("../../../cmd/api/orders_credit_e2e_test.go")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	ports.AddRoutes(mux, slog.New(slog.NewTextHandler(discardWriter{}, nil)), app.Application{}, stubVerifier{}, stubStampValidator{})
	isRoute := func(retry string) bool {
		method, path, _ := strings.Cut(retry, " ")
		path = strings.NewReplacer("{receiptId}", "r1", "{orderId}", "o1").Replace(path)
		req, _ := http.NewRequestWithContext(t.Context(), method, path, nil)
		_, pattern := mux.Handler(req)
		return pattern == retry
	}
	if p := stallProblems(ports.StalledStates, declaredStallCauses(t), string(e2e), isRoute); len(p) > 0 {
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
		e2e    string
		route  func(string) bool
		want   string
	}{
		"a new cause under an existing field": {[]ports.StalledState{{Cause: "a", Retry: "POST /a"}}, []string{"a", "b"}, `"a": {`, ok, "b: a StallCause with no state"},
		"a state of no cause":                 {[]ports.StalledState{{Cause: "a", Retry: "POST /a"}, {Cause: "z", Retry: "POST /z"}}, []string{"a"}, `"a": { "z": {`, ok, "z: a state of no StallCause"},
		"a state without its route":           {[]ports.StalledState{{Cause: "a"}}, []string{"a"}, `"a": {`, ok, "a: no registered Try again route"},
		"a route nobody serves":               {[]ports.StalledState{{Cause: "a", Retry: "POST /a"}}, []string{"a"}, `"a": {`, func(string) bool { return false }, "a: no registered Try again route"},
		"a state without its scenario":        {[]ports.StalledState{{Cause: "a", Retry: "POST /a"}}, []string{"a"}, `"b": {`, ok, "a: no end-to-end scenario"},
		"a cause twice":                       {[]ports.StalledState{{Cause: "a", Retry: "POST /a"}, {Cause: "a", Retry: "POST /a"}}, []string{"a"}, `"a": {`, ok, "a: registered twice"},
	} {
		found := stallProblems(tc.states, tc.causes, tc.e2e, tc.route)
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
