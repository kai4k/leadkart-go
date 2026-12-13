// saga_steps_arch_test.go — the saga steps' repositories join the transaction in ctx (ADR 0086).
//
// A saga participant's handler commits its effect, its ledger row and its reply in ONE
// transaction of its own module (design X4E §1). pg.Transactor.WithinTx and WithinTenantTx always
// BEGIN a transaction; the repositories must join the one in ctx. A repository function that
// opened its own (WithinTxPgx, WithinTxPgxTenant) without first joining would take a second
// connection and write or read outside the step's transaction: not atomic, and a deadlock on a
// small pool. The behavioural proofs on a one-connection pool (cmd/api saga e2e tests) catch it
// at run time; this gate catches the shape at review time.
//
// arch-test:no-synctest — purely-static analysis test; no goroutines, no time-bound, no DB.

package architecture_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestArch_SagaStepRepositoriesJoinTheTransactionInCtx fails on a repository function of a saga
// step that opens a transaction (WithinTxPgx, WithinTxPgxTenant) without first joining the one
// in ctx (pg.TxFromContext, or Transactor.JoinTxPgxTenant). The repositories are those the saga
// handlers use: Inventory batches, movements and stock requests; Orders orders and dispatch
// requests; Dispatch notes; Purchase receipts, debit notes, orders, bills and materials.
//
// What the gate cannot see is whether a step calls such a function at all, or a repository not
// in the list below; the one-connection-pool e2e proofs guard those.
//
// arch-test:no-negative-fixture — the assertion target is the text of production files; a
// fixture repository with a non-joining read would itself be a trap on the saga path.
func TestArch_SagaStepRepositoriesJoinTheTransactionInCtx(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	files := []string{
		"internal/inventory/adapters/batch_repository_pg.go",
		"internal/inventory/adapters/stock_movement_repository_pg.go",
		"internal/inventory/adapters/stock_request_repository_pg.go",
		"internal/orders/adapters/order_repository_pg.go",
		"internal/orders/adapters/dispatch_request_repository_pg.go",
		"internal/dispatch/adapters/consignment_note_repository_pg.go",
		"internal/purchase/adapters/goods_receipt_repository_pg.go",
		"internal/purchase/adapters/debit_note_repository_pg.go",
		"internal/purchase/adapters/purchase_order_repository_pg.go",
		"internal/purchase/adapters/bill_repository_pg.go",
		"internal/purchase/adapters/material_repository_pg.go",
	}
	for _, rel := range files {
		src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, rel, src, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			body := string(src[fset.Position(fd.Body.Pos()).Offset:fset.Position(fd.Body.End()).Offset])
			if strings.Contains(body, ".WithinTxPgx") && !strings.Contains(body, "TxFromContext") {
				t.Errorf("%s: %s opens a transaction without joining the one in ctx first (pg.TxFromContext or Transactor.JoinTxPgxTenant); on a saga step that is a second connection outside the step's transaction (ADR 0086)", rel, fd.Name.Name)
			}
		}
	}
}
