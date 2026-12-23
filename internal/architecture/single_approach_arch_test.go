// single_approach_arch_test.go — gates that enforce ONE canonical way of
// doing a thing, so a second approach can't drift in. These close the
// "two-sided invariant checked on one side" gaps that let real defects
// (the lead-purchase topic mismatch, the literal metadata-header drift)
// ship undetected.

package architecture_test

import (
	"fmt"
	"go/ast"
	"go/token"
	"strings"
	"testing"
)

// TestArch_MessageMetadataUsesHeaderConstants bans string literals as the
// key of a msg.Metadata.Set / .Get call. Producers (forwarders) and
// consumers (middleware, subscribers) must use the messaging.Header*
// constants so a rename can't silently desync them — three of the four
// outbox forwarders previously hand-typed "event_type"/"tenant_id", one
// typo away from breaking routing for that module.
//
// Scope: production — metadata keys are set/read by production forwarders
// and middleware; test files construct envelopes freely.
//
// arch-test:no-synctest — purely-static analysis test.
func TestArch_MessageMetadataUsesHeaderConstants(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_MessageMetadataUsesHeaderConstants", checkMessageMetadataUsesHeaderConstants)
}

func checkMessageMetadataUsesHeaderConstants(t *testing.T, root, ext string) []finding {
	t.Helper()

	var out []finding
	examined := 0

	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		examined++
		slash := rel
		if strings.Contains(slash, "/adapters/db/") { // generated
			return
		}
		fset, f := parseFile(t, rel, src)
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "Set" && sel.Sel.Name != "Get") {
				return true
			}
			// Receiver must be `<x>.Metadata` so we only match
			// message.Metadata.Set/Get, not arbitrary Set/Get calls.
			recv, ok := sel.X.(*ast.SelectorExpr)
			if !ok || recv.Sel.Name != "Metadata" {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			out = append(out, finding{key: rel, msg: fmt.Sprintf("line %d: msg.Metadata key %s is a string literal — use the messaging.Header* constants", fset.Position(lit.Pos()).Line, lit.Value)})
			return true
		})
	})

	return append(out, vacuous(examined, "Go file")...)
}

// TestArch_EventTypeFilterUsesConstant bans comparing a
// msg.Metadata.Get(HeaderEventType) result against a string LITERAL. The
// subscriber must compare against an imported topic constant (the
// producer's exported Topic), otherwise the producer and consumer
// strings can diverge — exactly the underscore/hyphen mismatch that
// silently dropped the entire Platform→CRM lead-purchase flow.
//
// Scope: production — subscriber filters live in production ports code;
// test files may compare against literals freely.
//
// arch-test:no-synctest — purely-static analysis test.
func TestArch_EventTypeFilterUsesConstant(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_EventTypeFilterUsesConstant", checkEventTypeFilterUsesConstant)
}

func checkEventTypeFilterUsesConstant(t *testing.T, root, ext string) []finding {
	t.Helper()

	var out []finding
	examined := 0

	// getsEventType reports whether expr is a call
	// `<x>.Get(<...>HeaderEventType)` — the event_type lookup.
	getsEventType := func(expr ast.Expr) bool {
		call, ok := expr.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return false
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Get" {
			return false
		}
		argSel, ok := call.Args[0].(*ast.SelectorExpr)
		if ok && argSel.Sel.Name == "HeaderEventType" {
			return true
		}
		if id, ok := call.Args[0].(*ast.Ident); ok && id.Name == "HeaderEventType" {
			return true
		}
		return false
	}

	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		examined++
		fset, f := parseFile(t, rel, src)
		ast.Inspect(f, func(n ast.Node) bool {
			bin, ok := n.(*ast.BinaryExpr)
			if !ok || (bin.Op != token.EQL && bin.Op != token.NEQ) {
				return true
			}
			// One side gets event_type, the other must NOT be a literal.
			eventSide := getsEventType(bin.X) || getsEventType(bin.Y)
			if !eventSide {
				return true
			}
			for _, side := range []ast.Expr{bin.X, bin.Y} {
				if lit, ok := side.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					out = append(out, finding{key: rel, msg: fmt.Sprintf("line %d: event_type compared against a string literal — compare the producer's exported Topic constant", fset.Position(lit.Pos()).Line)})
				}
			}
			return true
		})
	})

	return append(out, vacuous(examined, "Go file")...)
}
