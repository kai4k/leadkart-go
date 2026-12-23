// saga_steps_arch_test.go — the saga steps' repositories join the transaction in ctx (ADR 0086).
//
// A saga participant's handler commits its effect, its ledger row and its reply in ONE
// transaction of its own module (design X4E §1). pg.Transactor.WithinTx and WithinTenantTx always
// BEGIN a transaction; the repositories must join the one in ctx. A repository function that
// opened its own (WithinTxPgx, WithinTxPgxTenant) without first joining would take a second
// connection and write or read outside the step's transaction: not atomic, and a deadlock on a
// small pool. The behavioural proofs on a one-connection pool (cmd/api saga http tests) catch it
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

// sagaStepRepositories are the repository files the saga handlers use inside their transaction:
// Inventory batches, movements, stock requests and the policy replica; Orders orders and dispatch requests;
// Dispatch notes; Purchase receipts, debit notes, orders, bills, materials, suppliers and the policy replica.
// Not listed: inventory's product repository, whose ListPage legitimately opens its own transaction (the
// gate is per file, and a saga step reads products only by id, GetByID, which joins).
var sagaStepRepositories = []string{
	"internal/inventory/adapters/batch_repository_pg.go",
	"internal/inventory/adapters/stock_movement_repository_pg.go",
	"internal/inventory/adapters/stock_request_repository_pg.go",
	"internal/inventory/adapters/policy_replica_repository_pg.go",
	"internal/orders/adapters/order_repository_pg.go",
	"internal/orders/adapters/dispatch_request_repository_pg.go",
	"internal/dispatch/adapters/consignment_note_repository_pg.go",
	"internal/purchase/adapters/goods_receipt_repository_pg.go",
	"internal/purchase/adapters/debit_note_repository_pg.go",
	"internal/purchase/adapters/purchase_order_repository_pg.go",
	"internal/purchase/adapters/bill_repository_pg.go",
	"internal/purchase/adapters/material_repository_pg.go",
	"internal/purchase/adapters/supplier_repository_pg.go",
	"internal/purchase/adapters/policy_replica_repository_pg.go",
}

// TestArch_SagaStepRepositoriesJoinTheTransactionInCtx fails on a repository function of a saga
// step that opens a transaction (WithinTxPgx, WithinTxPgxTenant) without first joining the one
// in ctx (pg.TxFromContext, or Transactor.JoinTxPgxTenant).
//
// What the gate cannot see is whether a step calls such a function at all, or a repository not
// in the list; the one-connection-pool http proofs guard those.
func TestArch_SagaStepRepositoriesJoinTheTransactionInCtx(t *testing.T) {
	t.Parallel()
	t.Run("negative_fixture_fails", func(t *testing.T) {
		assertFixtureFindings(t, "TestArch_SagaStepRepositoriesJoinTheTransactionInCtx", checkSagaStepRepositories)
	})
	for _, f := range checkSagaStepRepositories(t, repoRoot(t), ".go") {
		t.Errorf("%s: %s", f.key, f.msg)
	}
}

// checkSagaStepRepositories reads each listed repository under root (a fixture holds some of them, named
// with ext) and reports the functions that open a transaction without joining the one in ctx.
func checkSagaStepRepositories(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	for _, rel := range sagaStepRepositories {
		src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(strings.TrimSuffix(rel, ".go")+ext)))
		if os.IsNotExist(err) && ext != ".go" {
			continue // a fixture holds only the files its cases need
		}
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
				out = append(out, finding{key: rel + ":" + fd.Name.Name, msg: "opens a transaction without joining the one in ctx first (pg.TxFromContext or Transactor.JoinTxPgxTenant); on a saga step that is a second connection outside the step's transaction (ADR 0086)"})
			}
		}
	}
	return out
}
