package host_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/ids"
)

// Home's recent payments order the rows of one day by id (`received_on DESC, id DESC`, home_facts.sql), which is creation
// order only while every receipt and payment id is a UUIDv7 minted in time order. The generator the wires hand the
// handlers is ids.NewV7, and no wire mints a receipt or payment id any other way.
func TestMoneyIDs_AreMintedAsUUIDv7InTimeOrder(t *testing.T) {
	t.Parallel()
	prev := ids.NewV7()
	for range 1000 {
		next := ids.NewV7()
		if next.Version() != 7 {
			t.Fatalf("ids.NewV7 minted version %d, want 7", next.Version())
		}
		if next.String() <= prev.String() {
			t.Fatalf("ids.NewV7 minted %s after %s: not increasing, so an id tie-break is not creation order", next, prev)
		}
		prev = next
	}
	if _, err := uuid.Parse(prev.String()); err != nil {
		t.Fatal(err)
	}
}

func TestWires_EveryReceiptAndPaymentIDGeneratorIsNewV7(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("wire_*.go")
	services, _ := filepath.Glob("../*/service/*.go") // a module may wire itself there
	files = append(files, services...)
	if err != nil || len(files) == 0 {
		t.Fatalf("wire files: %v (%d)", err, len(files))
	}
	// Orders wires its own handlers in its service package.
	files = append(files, filepath.Join("..", "orders", "service", "service.go"))
	checked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.FuncLit)
			if !ok || lit.Type.Results == nil || len(lit.Type.Results.List) != 1 {
				return true
			}
			sel, ok := lit.Type.Results.List[0].Type.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "ID" {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); !ok || (pkg.Name != "receipt" && pkg.Name != "payment") {
				return true
			}
			checked++
			v7 := false
			ast.Inspect(lit.Body, func(m ast.Node) bool {
				if c, ok := m.(*ast.CallExpr); ok {
					if s, ok := c.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "NewV7" {
						v7 = true
					}
				}
				return true
			})
			if !v7 {
				t.Errorf("%s: a %s.ID generator that does not mint ids.NewV7 (Home's in-day payment order relies on it)", f, sel.X.(*ast.Ident).Name)
			}
			return true
		})
	}
	if checked < 3 {
		t.Fatalf("found %d receipt/payment id generators in the wires, want at least 3 (the scan lost them)", checked)
	}
}
