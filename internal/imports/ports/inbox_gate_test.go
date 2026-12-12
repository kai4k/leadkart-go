package ports

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

// M4: one source for the gate. The imports routes admit a caller holding the import permission of any
// kind, and that set is exactly kindPermission's (the handlers' own rule). The gate's permissions are
// written out in AddRoutes (the route-gate table reads them there), so this pins them to the map.
func TestImportsGate_AdmitsExactlyTheKindsImportPermissions(t *testing.T) {
	t.Parallel()
	f, err := parser.ParseFile(token.NewFileSet(), "http.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var gate []string
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if sel, isSel := callName(call, ok); isSel && sel == "RequireAnyPermission" {
			for _, a := range call.Args[2:] {
				gate = append(gate, permissionAt(t, a))
			}
		}
		return true
	})
	want := slices.Sorted(maps.Values(kindPermission))
	slices.Sort(gate)
	if !slices.Equal(slices.Compact(want), gate) {
		t.Fatalf("the imports gate admits %v; kindPermission holds %v", gate, slices.Compact(want))
	}
}

func callName(call *ast.CallExpr, ok bool) (string, bool) {
	if !ok {
		return "", false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	return sel.Sel.Name, true
}

// permissionAt resolves `p.A.B` (p = permission.IdentityPermissions) to its permission name.
func permissionAt(t *testing.T, e ast.Expr) string {
	t.Helper()
	var path []string
	for {
		sel, ok := e.(*ast.SelectorExpr)
		if !ok {
			break
		}
		path = append([]string{sel.Sel.Name}, path...)
		e = sel.X
	}
	v := reflect.ValueOf(permission.IdentityPermissions)
	for _, field := range path {
		v = v.FieldByName(field)
		if !v.IsValid() {
			t.Fatalf("cannot resolve the gate permission p.%s", strings.Join(path, "."))
		}
	}
	return v.String()
}

// M3: an edit that repeats another open row is refused naming that row (twin_row_id), so the web can
// open it.
func TestInboxHTTP_RetryNamesTheTwin(t *testing.T) {
	t.Parallel()
	a, rows := inboxApp(t)
	twin := inbox.ID("0190d000-0000-7000-8000-0000000000f9")
	holdInbox(t, rows, twin, "products", "P9", `{"name":"NEMOCIN","sku":"NEM500-B","source_key":"P9"}`, nil)
	rec := serveInbox(t, a, importer(permission.IdentityPermissions.Inventory.Catalog.Import), http.MethodPost,
		"/api/v1/imports/inbox/"+productRow.String()+"/retry", "", `{"version":0,"payload":{"source_key":"P9","name":"NEMOCIN","sku":"NEM500-B"}}`)
	wantProblem(t, rec, http.StatusConflict, ErrCodeInboxRowDuplicate)
	if !strings.Contains(rec.Body.String(), `"twin_row_id":"`+twin.String()+`"`) {
		t.Fatalf("body = %s, want twin_row_id %s", rec.Body.String(), twin)
	}
}

// M2: a child chunk another transaction raced stays open, and the retry's answer says which rows.
func TestInboxHTTP_RetryAnswersTheChildrenARaceLeftOpen(t *testing.T) {
	t.Parallel()
	a, rows := inboxApp(t)
	raced := inbox.ID("0190d000-0000-7000-8000-0000000000b2")
	holdInbox(t, rows, raced, "opening_receivables", "X1", `{"party_key":"P9","source_key":"X1","note":"race"}`, &inbox.Ref{Kind: "products", SourceKey: "P9"})
	rec := serveInbox(t, a, importer(permission.IdentityPermissions.Inventory.Catalog.Import, permission.IdentityPermissions.Orders.Customers.Import),
		http.MethodPost, "/api/v1/imports/inbox/"+productRow.String()+"/retry", "", `{"version":0,"payload":{"source_key":"P9","name":"NEMOCIN","sku":"NEM500-B"}}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"children_left_open":["`+raced.String()+`"]`) {
		t.Fatalf("answer = %d %s, want 200 naming %s left open", rec.Code, rec.Body.String(), raced)
	}
	if d := decodeRow(t, rec); d.Status != "resolved" {
		t.Fatalf("row = %+v, want resolved", d)
	}
}

// T11 review m1: a retry that left no child open answers no children_left_open member at all (openapi:
// absent when every child chunk committed), never an empty list.
func TestInboxHTTP_APlainRetryAnswersNoChildrenLeftOpen(t *testing.T) {
	t.Parallel()
	a, _ := inboxApp(t)
	rec := serveInbox(t, a, importer(permission.IdentityPermissions.Inventory.Catalog.Import), http.MethodPost,
		"/api/v1/imports/inbox/"+productRow.String()+"/retry", "", `{"version":0,"payload":{"source_key":"P9","name":"NEMOCIN","sku":"NEM500-B"}}`)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "children_left_open") {
		t.Fatalf("answer = %d %s, want 200 without children_left_open", rec.Code, rec.Body.String())
	}
}

// Design D5 (review L0 round 1): every import kind reads by the permission that runs it, so no kind
// answers import_kind_unavailable: customers by crm.customers.import, opening payables by the
// suppliers' import permission, opening receivables with the customer accounts.
func TestKindPermission_EveryKindReadsByItsImportPermission(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	want := map[bulkimport.Kind]string{
		bulkimport.KindUsers:              p.Users.Import,
		bulkimport.KindSuppliers:          p.Purchase.Suppliers.Import,
		bulkimport.KindProducts:           p.Inventory.Catalog.Import,
		bulkimport.KindBatches:            p.Inventory.Catalog.Import,
		bulkimport.KindCustomers:          p.Crm.Customers.Import,
		bulkimport.KindCustomerAccounts:   p.Orders.Customers.Import,
		bulkimport.KindOpeningReceivables: p.Orders.Customers.Import,
		bulkimport.KindOpeningPayables:    p.Purchase.Suppliers.Import,
	}
	if !maps.Equal(kindPermission, want) {
		t.Fatalf("kindPermission = %v, want %v", kindPermission, want)
	}
	for _, k := range bulkimport.Kinds() {
		if _, ok := kindPermission[k]; !ok {
			t.Errorf("kind %s has no read permission", k)
		}
	}
}
