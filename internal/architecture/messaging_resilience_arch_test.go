// messaging_resilience_arch_test.go — locks ADR 0067 Watermill middleware order
// into router.go. Middleware order is load-bearing and invisible to the type system.
//
// arch-test:no-synctest — purely-static AST analysis of one file.
package architecture_test

import (
	"fmt"
	"go/ast"
	"go/printer"
	"path/filepath"
	"strings"
	"testing"
)

const messagingDir = "internal/common/messaging"

// messagingSource returns the file named base of the messaging substrate,
// keyed by its repo-relative path; ok is false when the tree lacks it.
func messagingSource(t *testing.T, root, ext, base string) (rel string, src []byte, ok bool) {
	t.Helper()
	walkSources(t, root, messagingDir, ext, false, func(r string, b []byte) {
		if filepath.Base(r) == base {
			rel, src, ok = r, b, true
		}
	})
	return rel, src, ok
}

// renderAddMiddlewareCalls returns each .AddMiddleware argument list of router.go.
func renderAddMiddlewareCalls(t *testing.T, rel string, src []byte) [][]string {
	t.Helper()
	fset, f := parseFile(t, rel, src)
	var calls [][]string
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "AddMiddleware" {
			return true
		}
		args := make([]string, 0, len(call.Args))
		for _, a := range call.Args {
			var sb strings.Builder
			if perr := printer.Fprint(&sb, fset, a); perr != nil {
				t.Fatalf("render arg: %v", perr)
			}
			args = append(args, sb.String())
		}
		calls = append(calls, args)
		return true
	})
	return calls
}

func contains(ss []string, sub string) int {
	for i, s := range ss {
		if strings.Contains(s, sub) {
			return i
		}
	}
	return -1
}

// TestArch_MessagingMiddlewareOrderResilient asserts the per-handler stack
// is exactly PoisonQueue → Idempotency → Audit → Retry → Recoverer (so
// panics retry, the DLQ fires only after exhaustion, and a poisoned message
// is NOT marked processed — Idempotency sits INSIDE PoisonQueue so the dedup
// row is written only on genuine success), and that the global setup chain
// does NOT carry Recoverer (which would make it outermost and defeat
// panic-retry — the original P0).
func TestArch_MessagingMiddlewareOrderResilient(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_MessagingMiddlewareOrderResilient", checkMessagingMiddlewareOrder)
}

func checkMessagingMiddlewareOrder(t *testing.T, root, ext string) []finding {
	t.Helper()
	rel, src, ok := messagingSource(t, root, ext, "router.go")
	if !ok {
		return []finding{{key: messagingDir + "/router.go", msg: "router.go not found"}}
	}
	calls := renderAddMiddlewareCalls(t, rel, src)
	if len(calls) == 0 {
		return []finding{{key: rel, msg: "no .AddMiddleware calls found"}}
	}

	// Per-handler stack: the call containing both Idempotency and poison.
	var stack []string
	for _, c := range calls {
		if contains(c, "Idempotency") >= 0 && contains(c, "poison") >= 0 {
			stack = c
			break
		}
	}
	if stack == nil {
		return []finding{{key: rel + ":stack", msg: "per-handler AddMiddleware stack (Idempotency + poison) not found"}}
	}
	var out []finding
	prev := -1
	for _, want := range []string{"poison", "Idempotency", "Audit", "retry", "Recoverer"} {
		at := contains(stack, want)
		if at < 0 {
			out = append(out, finding{key: rel + ":missing:" + want, msg: fmt.Sprintf("per-handler stack missing %q (got %v)", want, stack)})
			continue
		}
		if at <= prev {
			out = append(out, finding{key: rel + ":order:" + want, msg: fmt.Sprintf("per-handler stack out of order: %q at %d, expected after %d (got %v)", want, at, prev, stack)})
		}
		prev = at
	}
	if last := stack[len(stack)-1]; !strings.Contains(last, "Recoverer") {
		out = append(out, finding{key: rel + ":innermost", msg: fmt.Sprintf("Recoverer must be INNERMOST (last arg) so panics retry; got last=%q", last)})
	}

	// Global setup chain (Correlation/Trace/Tenant) must NOT include Recoverer.
	for _, c := range calls {
		if (contains(c, "CorrelationID") >= 0 || contains(c, "TenantContext") >= 0) && contains(c, "Recoverer") >= 0 {
			out = append(out, finding{key: rel + ":global-recoverer", msg: fmt.Sprintf("global setup AddMiddleware must not contain Recoverer (would be outermost, panics skip Retry): %v", c)})
		}
	}
	return out
}

// TestArch_PoisonQueueWired asserts the DLQ machinery is present: router.go
// constructs a PoisonQueueWithFilter against DeadLetterTopic, and the
// NonRetryable sentinel is wired into the retry ShouldRetry decision.
//
// Scope: production — inspects router.go + errors.go (non-test substrate).
func TestArch_PoisonQueueWired(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_PoisonQueueWired", checkPoisonQueueWired)
}

func checkPoisonQueueWired(t *testing.T, root, ext string) []finding {
	t.Helper()
	routerRel, router, okR := messagingSource(t, root, ext, "router.go")
	errorsRel, errs, okE := messagingSource(t, root, ext, "errors.go")
	var out []finding
	if !okR {
		out = append(out, finding{key: messagingDir + "/router.go", msg: "router.go not found"})
	}
	if !okE {
		out = append(out, finding{key: messagingDir + "/errors.go", msg: "errors.go not found"})
	}
	for _, c := range []struct {
		key, msg string
		ok       bool
	}{
		{routerRel + ":poison-queue", "router.go does not construct a PoisonQueueWithFilter (no DLQ salvage)", okR && strings.Contains(string(router), "PoisonQueueWithFilter")},
		{routerRel + ":dead-letter-topic", "router.go does not reference DeadLetterTopic", okR && strings.Contains(string(router), "DeadLetterTopic")},
		{routerRel + ":is-non-retryable", "router.go retry middleware does not consult IsNonRetryable (ShouldRetry)", okR && strings.Contains(string(router), "IsNonRetryable")},
		{errorsRel + ":sentinel", "messaging/errors.go missing NonRetryable / IsNonRetryable sentinel", okE && strings.Contains(string(errs), "func NonRetryable(") && strings.Contains(string(errs), "func IsNonRetryable(")},
	} {
		if okR && okE && !c.ok {
			out = append(out, finding{key: c.key, msg: c.msg})
		}
	}
	return out
}
