package ports

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/imports/app"
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
	"github.com/leadkart/leadkart-go/internal/imports/app/query"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox/inboxtest"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

var (
	productRow = inbox.ID("0190d000-0000-7000-8000-000000000009")
	batchRow   = inbox.ID("0190d000-0000-7000-8000-0000000000b1")
	recordP9   = "0190e000-0000-7000-8000-000000000009"
)

type inlineUoW struct{}

func (inlineUoW) WithinTenantTx(ctx context.Context, _ tenancy.ID, fn func(context.Context) error) error {
	return fn(ctx)
}

// holdInbox holds one row of the tenant in rows: to fix (its SKU clashes), or waiting for waitingFor.
func holdInbox(t *testing.T, rows *inboxtest.FakeRepository, id inbox.ID, kind, key, payload string, waitingFor *inbox.Ref) {
	t.Helper()
	sum := sha256.Sum256([]byte(payload))
	reasons := []inbox.Reason{{Code: "clashes_with", Field: "sku", RecordID: recordP9}}
	if waitingFor != nil {
		reasons = []inbox.Reason{{Code: "waiting_for", Field: "product_key", Ref: waitingFor}}
	}
	r, err := inbox.NewRow(inbox.NewRowInput{ID: id, TenantID: tenancy.ID(httpTenant), ImportID: uuid.NewString(), Kind: kind,
		SourceKey: key, Payload: []byte(payload), Fingerprint: sum[:], Reasons: reasons, WaitingFor: waitingFor,
		Actor: importlog.Actor{MembershipID: httpActor}, Now: httpNow})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rows.AddMany(t.Context(), r); err != nil {
		t.Fatal(err)
	}
}

// inboxApp is the imports app over in-memory fakes: product P9 to fix, batch B1 waiting for it.
func inboxApp(t *testing.T) (app.Application, *inboxtest.FakeRepository) {
	t.Helper()
	rows := inboxtest.NewFakeRepository()
	holdInbox(t, rows, productRow, "products", "P9", `{"name":"NEMOCIN","sku":"NEM500","source_key":"P9"}`, nil)
	holdInbox(t, rows, batchRow, "batches", "B1", `{"product_key":"P9","source_key":"B1"}`, &inbox.Ref{Kind: "products", SourceKey: "P9"})
	clock := func() time.Time { return httpNow }
	return app.Application{
		Commands: app.Commands{DismissRow: command.NewDismissRowHandler(inlineUoW{}, rows, clock),
			EditRow: command.NewEditRowHandler(rows, clock)},
		Queries: app.Queries{ListInbox: query.NewListInboxHandler(rows), GetInboxRow: query.NewGetInboxRowHandler(rows)},
	}, rows
}

// importer is a member of the tenant at the admin tier holding perms.
func importer(perms ...string) *jwt.Claims {
	c := memberClaims(false)
	admin := 10
	c.Permissions, c.Rank = perms, &admin
	return c
}

func serveInbox(t *testing.T, a app.Application, c *jwt.Claims, method, target, _, body string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux() // the routes as AddRoutes registers them, behind a gate the caller passed
	log := silentLogFn()
	mux.Handle("GET /api/v1/imports/inbox", handleListInbox(log, a))
	mux.Handle("GET /api/v1/imports/inbox/{rowId}", handleGetInboxRow(log, a))
	mux.Handle("PATCH /api/v1/imports/inbox/{rowId}", handleEditInboxRow(log, a))
	mux.Handle("POST /api/v1/imports/inbox/{rowId}/dismiss", handleDismissInboxRow(log, a))
	ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(c.TenantID))
	r := httptest.NewRequestWithContext(ctx, method, target, strings.NewReader(body))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, r)
	return rec
}

func decodeRow(t *testing.T, rec *httptest.ResponseRecorder) InboxRowDto {
	t.Helper()
	var d InboxRowDto
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}
	return d
}

func TestInboxHTTP_KindNeedsItsImportPermission(t *testing.T) {
	t.Parallel()
	a, _ := inboxApp(t)
	p := permission.IdentityPermissions
	suppliersOnly := importer(p.Purchase.Suppliers.Import)
	wantProblem(t, serveInbox(t, a, suppliersOnly, http.MethodGet, "/api/v1/imports/inbox?kind=products", "", ""), http.StatusForbidden, ErrCodeForbidden)
	wantProblem(t, serveInbox(t, a, suppliersOnly, http.MethodGet, "/api/v1/imports/inbox/"+productRow.String(), "", ""), http.StatusNotFound, ErrCodeInboxRowNotFound)
	wantProblem(t, serveInbox(t, a, suppliersOnly, http.MethodPatch, "/api/v1/imports/inbox/"+productRow.String(), "", `{"version":0,"payload":{"source_key":"P9"}}`),
		http.StatusNotFound, ErrCodeInboxRowNotFound)
	wantProblem(t, serveInbox(t, a, suppliersOnly, http.MethodPost, "/api/v1/imports/inbox/"+productRow.String()+"/dismiss", "", `{"version":0,"reason":"x"}`),
		http.StatusNotFound, ErrCodeInboxRowNotFound)

	// no kind asked: the kinds the caller may import, here none of the held rows
	rec := serveInbox(t, a, suppliersOnly, http.MethodGet, "/api/v1/imports/inbox", "", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"items":[]`) {
		t.Fatalf("list = %d %s, want 200 and no items", rec.Code, rec.Body.String())
	}
	catalog := importer(p.Inventory.Catalog.Import)
	rec = serveInbox(t, a, catalog, http.MethodGet, "/api/v1/imports/inbox", "", "")
	var page ListInboxResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != http.StatusOK || len(page.Items) != 2 {
		t.Fatalf("list = %d %s, want both catalogue rows", rec.Code, rec.Body.String())
	}
	for target, code := range map[string]string{
		"/api/v1/imports/inbox?kind=users":           ErrCodeInvalidFilter,
		"/api/v1/imports/inbox?kind=nope":            ErrCodeInvalidFilter,
		"/api/v1/imports/inbox?status=closed":        ErrCodeInvalidFilter,
		"/api/v1/imports/inbox?import_id=x":          ErrCodeInvalidFilter,
		"/api/v1/imports/inbox?cursor=nope":          ErrCodeInvalidCursor,
		"/api/v1/imports/inbox?kind=products&kind=x": ErrCodeInvalidFilter,
	} {
		wantProblem(t, serveInbox(t, a, catalog, http.MethodGet, target, "", ""), http.StatusBadRequest, code)
	}
	wantProblem(t, serveInbox(t, a, catalog, http.MethodGet, "/api/v1/imports/inbox/nope", "", ""), http.StatusBadRequest, ErrCodeInvalidRowID)
}

func TestInboxHTTP_GetAnswersTheRowAndItsChildren(t *testing.T) {
	t.Parallel()
	a, _ := inboxApp(t)
	rec := serveInbox(t, a, importer(permission.IdentityPermissions.Inventory.Catalog.Import), http.MethodGet,
		"/api/v1/imports/inbox/"+strings.ToUpper(productRow.String()), "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get = %d %s", rec.Code, rec.Body.String())
	}
	d := decodeRow(t, rec)
	if d.ID != productRow.String() || d.Kind != "products" || d.SourceKey != "P9" || d.Status != "open" || d.Version != 0 ||
		len(d.Reasons) != 1 || d.Reasons[0].Code != "clashes_with" || d.WaitingFor != nil ||
		len(d.WaitingChildren) != 1 || d.WaitingChildren[0] != (InboxChildDto{ID: batchRow.String(), Kind: "batches", SourceKey: "B1", Status: "open"}) ||
		d.WaitingChildrenTotal != 1 || !strings.Contains(rec.Body.String(), `"waiting_children_total":1`) {
		t.Fatalf("row = %+v", d)
	}
	if !strings.Contains(rec.Body.String(), `"payload":{"name":"NEMOCIN"`) || d.RecordID != "" {
		t.Fatalf("body = %s: want the payload as an object and no record_id on an open row", rec.Body.String())
	}
}

// A PATCH answers the row as its GET (ADR 0074) and lands nothing; a stale version, a closed row, an
// edited key and a non-string member are refused with their codes.
func TestImportsHTTP_PatchAnswersTheRow(t *testing.T) {
	t.Parallel()
	catalog := importer(permission.IdentityPermissions.Inventory.Catalog.Import)
	a, _ := inboxApp(t)
	patch := func(body string) *httptest.ResponseRecorder {
		return serveInbox(t, a, catalog, http.MethodPatch, "/api/v1/imports/inbox/"+productRow.String(), "", body)
	}
	wantProblem(t, patch(`{"version":3,"payload":{"source_key":"P9"}}`), http.StatusConflict, ErrCodeVersionConflict)
	wantProblem(t, patch(`{"payload":{"source_key":"P9"}}`), http.StatusBadRequest, ErrCodeInvalidBody)
	wantProblem(t, patch(`{"version":0}`), http.StatusBadRequest, ErrCodeInvalidBody)
	wantProblem(t, patch(`{"version":0,"payload":{"source_key":"P9"},"colour":1}`), http.StatusBadRequest, ErrCodeInvalidBody)
	rec := patch(`{"version":0,"payload":{"source_key":"P10","name":"NEMOCIN","sku":"NEM500-B"}}`)
	wantProblem(t, rec, http.StatusUnprocessableEntity, ErrCodeInboxPayloadInvalid)
	if !strings.Contains(rec.Body.String(), `"source_key":["not_editable"]`) {
		t.Fatalf("body = %s, want errors.source_key not_editable", rec.Body.String())
	}
	rec = patch(`{"version":0,"payload":{"source_key":"P9","mrp":12.5}}`)
	wantProblem(t, rec, http.StatusUnprocessableEntity, ErrCodeInboxPayloadInvalid)
	if !strings.Contains(rec.Body.String(), `"mrp":["invalid"]`) {
		t.Fatalf("body = %s, want errors.mrp invalid", rec.Body.String())
	}

	rec = patch(`{"version":0,"payload":{"source_key":"P9","name":"NEMOCIN 500","sku":"NEM500-B"}}`)
	d := decodeRow(t, rec)
	if rec.Code != http.StatusOK || d.Status != "open" || d.Version != 1 ||
		!strings.Contains(rec.Body.String(), `"payload":{"name":"NEMOCIN 500"`) || len(d.WaitingChildren) != 1 || d.WaitingChildren[0].Status != "open" {
		t.Fatalf("edited: %d %s, want the open row at version 1 with its new payload and its child still waiting", rec.Code, rec.Body.String())
	}
}

func TestInboxHTTP_Dismiss(t *testing.T) {
	t.Parallel()
	a, rows := inboxApp(t)
	catalog := importer(permission.IdentityPermissions.Inventory.Catalog.Import)
	dismiss := func(body string) *httptest.ResponseRecorder {
		return serveInbox(t, a, catalog, http.MethodPost, "/api/v1/imports/inbox/"+productRow.String()+"/dismiss", "", body)
	}
	rec := dismiss(`{"version":0,"reason":"   "}`)
	wantProblem(t, rec, http.StatusUnprocessableEntity, ErrCodeInboxDismissInvalid)
	if !strings.Contains(rec.Body.String(), `"reason":["required"]`) {
		t.Fatalf("body = %s", rec.Body.String())
	}
	rec = dismiss(`{"version":0,"reason":"Duplicate of NEMOCIN 500"}`)
	if d := decodeRow(t, rec); rec.Code != http.StatusOK || d.Status != "dismissed" || d.DismissReason != "Duplicate of NEMOCIN 500" {
		t.Fatalf("dismiss = %d %s", rec.Code, rec.Body.String())
	}
	child, err := rows.GetByID(t.Context(), tenancy.ID(httpTenant), batchRow)
	if err != nil || child.Reasons()[0].Code != inbox.CodeParentDismissed {
		t.Fatalf("child = %+v, %v; want parent_dismissed", child, err)
	}
}

// The row names its last editor (ADR 0087): a member by membership id; LeadKart staff as
// edited_by_support to the company and by person id to a platform operator only (ADR 0076). A row never
// edited names no editor.
func TestInboxHTTP_TheRowNamesItsLastEditor(t *testing.T) {
	t.Parallel()
	catalog := importer(permission.IdentityPermissions.Inventory.Catalog.Import)
	a, rows := inboxApp(t)
	target := "/api/v1/imports/inbox/" + productRow.String()
	rec := serveInbox(t, a, catalog, http.MethodGet, target, "", "")
	if d := decodeRow(t, rec); rec.Code != http.StatusOK || d.EditedBySupport || strings.Contains(rec.Body.String(), `"edited_at"`) ||
		strings.Contains(rec.Body.String(), `"edited_by_membership_id"`) {
		t.Fatalf("held row = %d %s, want no editor", rec.Code, rec.Body.String())
	}

	rec = serveInbox(t, a, catalog, http.MethodPatch, target, "", `{"version":0,"payload":{"source_key":"P9","name":"NEMOCIN 500","sku":"NEM500-B"}}`)
	if d := decodeRow(t, rec); rec.Code != http.StatusOK || d.EditedByMembershipID != httpActor.String() || d.EditedBySupport ||
		!d.EditedAt.Equal(httpNow) || d.EditedByOperatorPersonID != "" {
		t.Fatalf("member edit = %d %s, want the member and the time", rec.Code, rec.Body.String())
	}

	staff := importlog.PersonID(uuid.NewString())
	payload := []byte(`{"name":"NEMOCIN 250","sku":"NEM500-B","source_key":"P9"}`)
	sum := sha256.Sum256(payload)
	if err := rows.UpdateByID(t.Context(), tenancy.ID(httpTenant), productRow, func(r *inbox.Row) (bool, error) {
		return true, r.Edit(payload, sum[:], "P9", importlog.Actor{OperatorPersonID: staff}, httpNow.Add(time.Minute))
	}); err != nil {
		t.Fatal(err)
	}
	rec = serveInbox(t, a, catalog, http.MethodGet, target, "", "")
	if d := decodeRow(t, rec); rec.Code != http.StatusOK || !d.EditedBySupport || d.EditedByMembershipID != "" ||
		strings.Contains(rec.Body.String(), staff.String()) || !d.EditedAt.Equal(httpNow.Add(time.Minute)) {
		t.Fatalf("company read of a staff edit = %d %s, want edited_by_support and no staff person", rec.Code, rec.Body.String())
	}
	op := &jwt.Claims{TenantID: httpTenant, TenantSlug: authn.PlatformTenantSlug, IsPlatform: true, IsSuperUser: true,
		MembershipID: uuid.NewString()}
	rec = serveInbox(t, a, op, http.MethodGet, target, "", "")
	if d := decodeRow(t, rec); rec.Code != http.StatusOK || !d.EditedBySupport || d.EditedByOperatorPersonID != staff.String() {
		t.Fatalf("operator read of a staff edit = %d %s, want the staff person", rec.Code, rec.Body.String())
	}
}

// M4: one source for the gate. The imports routes admit a caller holding the import permission of any
// kind, and that set is exactly authn.ImportPermission's over the kinds (the handlers' own rule). The gate's permissions are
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
	var want []string
	for _, k := range bulkimport.Kinds() {
		perm, _ := authn.ImportPermission(k)
		want = append(want, perm)
	}
	slices.Sort(want)
	slices.Sort(gate)
	if !slices.Equal(slices.Compact(want), gate) {
		t.Fatalf("the imports gate admits %v; ImportPermission holds %v", gate, slices.Compact(want))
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
func TestInboxHTTP_PatchNamesTheTwin(t *testing.T) {
	t.Parallel()
	a, rows := inboxApp(t)
	twin := inbox.ID("0190d000-0000-7000-8000-0000000000f9")
	holdInbox(t, rows, twin, "products", "P9", `{"name":"NEMOCIN","sku":"NEM500-B","source_key":"P9"}`, nil)
	rec := serveInbox(t, a, importer(permission.IdentityPermissions.Inventory.Catalog.Import), http.MethodPatch,
		"/api/v1/imports/inbox/"+productRow.String(), "", `{"version":0,"payload":{"source_key":"P9","name":"NEMOCIN","sku":"NEM500-B"}}`)
	wantProblem(t, rec, http.StatusConflict, ErrCodeInboxRowDuplicate)
	if !strings.Contains(rec.Body.String(), `"twin_row_id":"`+twin.String()+`"`) {
		t.Fatalf("body = %s, want twin_row_id %s", rec.Body.String(), twin)
	}
}

// Design D5 (review L0 round 1): every import kind reads by the permission that runs it, so no kind
// answers import_kind_unavailable (the table itself is authn.ImportPermission's, pinned in authn).
func TestKindPermission_EveryKindReadsByItsImportPermission(t *testing.T) {
	t.Parallel()
	for _, k := range bulkimport.Kinds() {
		if _, ok := authn.ImportPermission(k); !ok {
			t.Errorf("kind %s has no read permission", k)
		}
	}
}
