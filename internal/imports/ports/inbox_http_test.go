package ports

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/imports/app"
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
	"github.com/leadkart/leadkart-go/internal/imports/app/query"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog/importlogtest"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox/inboxtest"
)

var (
	productRow = inbox.ID("0190d000-0000-7000-8000-000000000009")
	batchRow   = inbox.ID("0190d000-0000-7000-8000-0000000000b1")
	recordP9   = "0190e000-0000-7000-8000-000000000009"
)

type inlineUoW struct{}

func (inlineUoW) WithinTenantTx(ctx context.Context, _ string, fn func(context.Context) error) error {
	return fn(ctx)
}

// WithinSavepoint runs fn: the fakes keep no transaction to roll back.
func (inlineUoW) WithinSavepoint(ctx context.Context, fn func(context.Context) error) error {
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
	r, err := inbox.NewRow(inbox.NewRowInput{ID: id, TenantID: tenant.ID(httpTenant), ImportID: uuid.NewString(), Kind: kind,
		SourceKey: key, Payload: []byte(payload), Fingerprint: sum[:], Reasons: reasons, WaitingFor: waitingFor,
		Actor: importlog.Actor{MembershipID: httpActor}, Now: httpNow})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rows.AddOrRefreshTwins(t.Context(), r); err != nil {
		t.Fatal(err)
	}
}

// landsAll lands every row created, resolving its open inbox rows as the kind's claim does; a payload
// with "clash" in it stays to fix, one with "race" meets a key another transaction took.
type landsAll struct{ rows *inboxtest.FakeRepository }

func (l landsAll) Land(ctx context.Context, in command.LandRows) ([]bulkimport.Landed, error) {
	out := make([]bulkimport.Landed, len(in.Payloads))
	for i, p := range in.Payloads {
		var row struct {
			Key string `json:"source_key"`
		}
		if err := json.Unmarshal(p, &row); err != nil {
			return nil, err
		}
		switch {
		case strings.Contains(string(p), "race"):
			return nil, bulkimport.ErrConflict
		case strings.Contains(string(p), "clash"):
			out[i] = bulkimport.Landed{Index: i, SourceKey: row.Key, State: bulkimport.StateToFix,
				Reasons: []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "sku", RecordID: recordP9}}}
			continue
		}
		out[i] = bulkimport.Landed{Index: i, SourceKey: row.Key, State: bulkimport.StateCreated, ID: recordP9}
		if err := l.rows.UpdateOpenByKeys(ctx, in.TenantID, string(in.Kind), []string{row.Key}, func(r *inbox.Row) (bool, error) {
			return true, r.Resolve(recordP9, inbox.LandedCreated, httpNow)
		}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// inboxApp is the imports app over in-memory fakes: product P9 to fix, batch B1 waiting for it.
func inboxApp(t *testing.T) (app.Application, *inboxtest.FakeRepository) {
	t.Helper()
	rows := inboxtest.NewFakeRepository()
	holdInbox(t, rows, productRow, "products", "P9", `{"name":"NEMOCIN","sku":"NEM500","source_key":"P9"}`, nil)
	holdInbox(t, rows, batchRow, "batches", "B1", `{"product_key":"P9","source_key":"B1"}`, &inbox.Ref{Kind: "products", SourceKey: "P9"})
	landers := map[bulkimport.Kind]command.RowLander{}
	for _, k := range bulkimport.Kinds() {
		landers[k] = landsAll{rows: rows}
	}
	clock := func() time.Time { return httpNow }
	retry := command.NewRetryRowHandler(inlineUoW{}, rows, importlogtest.NewFakeRepository(), landers, clock)
	return app.Application{
		Commands: app.Commands{RetryRow: &retry, DismissRow: command.NewDismissRowHandler(inlineUoW{}, rows, clock)},
		Queries:  app.Queries{ListInbox: query.NewListInboxHandler(rows), GetInboxRow: query.NewGetInboxRowHandler(rows)},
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
	mux.Handle("POST /api/v1/imports/inbox/{rowId}/retry", handleRetryInboxRow(log, a))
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
	wantProblem(t, serveInbox(t, a, suppliersOnly, http.MethodPost, "/api/v1/imports/inbox/"+productRow.String()+"/retry", "", `{"version":0}`),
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

// A retry answers the row as its GET (ADR 0074); a stale version, a closed row, an edited key and a
// race are refused with their codes.
func TestInboxHTTP_Retry(t *testing.T) {
	t.Parallel()
	catalog := importer(permission.IdentityPermissions.Inventory.Catalog.Import)
	retry := func(a app.Application, body string) *httptest.ResponseRecorder {
		return serveInbox(t, a, catalog, http.MethodPost, "/api/v1/imports/inbox/"+productRow.String()+"/retry", "", body)
	}
	a, _ := inboxApp(t)
	wantProblem(t, retry(a, `{"version":3}`), http.StatusConflict, ErrCodeVersionConflict)
	wantProblem(t, retry(a, `{}`), http.StatusBadRequest, ErrCodeInvalidBody)
	wantProblem(t, retry(a, `{"version":0,"colour":1}`), http.StatusBadRequest, ErrCodeInvalidBody)
	rec := retry(a, `{"version":0,"payload":{"source_key":"P10","name":"NEMOCIN","sku":"NEM500-B"}}`)
	wantProblem(t, rec, http.StatusUnprocessableEntity, ErrCodeInboxPayloadInvalid)
	if !strings.Contains(rec.Body.String(), `"source_key":["not_editable"]`) {
		t.Fatalf("body = %s, want errors.source_key not_editable", rec.Body.String())
	}
	// The fakes keep no transaction, so the race runs on its own app: Postgres rolls the edit back.
	raced, _ := inboxApp(t)
	wantProblem(t, retry(raced, `{"version":0,"payload":{"source_key":"P9","name":"race"}}`), http.StatusConflict, bulkimport.ErrCodeConflict)

	rec = retry(a, `{"version":0,"payload":{"source_key":"P9","name":"clash"}}`)
	if d := decodeRow(t, rec); rec.Code != http.StatusOK || d.Status != "open" || d.Version != 2 {
		t.Fatalf("still to fix: %d %s", rec.Code, rec.Body.String())
	}
	rec = retry(a, `{"version":2,"payload":{"source_key":"P9","name":"NEMOCIN 500","sku":"NEM500-B"}}`)
	d := decodeRow(t, rec)
	if rec.Code != http.StatusOK || d.Status != "resolved" || d.RecordID != recordP9 || d.ResolvedState != "created" ||
		len(d.WaitingChildren) != 1 || d.WaitingChildren[0].Status != "resolved" {
		t.Fatalf("fixed: %d %s", rec.Code, rec.Body.String())
	}
	wantProblem(t, retry(a, `{"version":`+strconv.FormatInt(d.Version, 10)+`}`), http.StatusConflict, ErrCodeInboxRowClosed)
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
	child, err := rows.GetByID(t.Context(), tenant.ID(httpTenant), batchRow)
	if err != nil || child.Reasons()[0].Code != inbox.CodeParentDismissed {
		t.Fatalf("child = %+v, %v; want parent_dismissed", child, err)
	}
}
