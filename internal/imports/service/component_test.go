//go:build integration

// SQL-CONTRACT COVERAGE for this file (ADR 0062): none of its own. This is the module's component test:
// the Imports built by this package, driven through its real HTTP routes and event handlers. The rules
// are proven in domain/, app/ and ports/; the SQL in adapters/.
//
// arch-test:no-timeout-needed — in-process handlers over a local database.

package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	jwtv5 "github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
	importsports "github.com/leadkart/leadkart-go/internal/imports/ports"
	"github.com/leadkart/leadkart-go/internal/imports/service"
	inventoryevents "github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

// nolint:gochecknoglobals // canonical TestMain shared-fixture pattern
var sharedPG *pgtest.Container

func TestMain(m *testing.M) {
	code := pgtest.RunMain(m, pgtest.Config{}, func(c *pgtest.Container) { sharedPG = c })
	if err := goleak.Find(pgtest.GoleakOptions()...); err != nil && code == 0 {
		_, _ = os.Stderr.WriteString("goleak: " + err.Error() + "\n")
		code = 1
	}
	os.Exit(code)
}

type fakeTokens map[string]*tokenclaims.Claims

func (f fakeTokens) Verify(token string) (*tokenclaims.Claims, error) {
	if c, ok := f[token]; ok {
		return c, nil
	}
	return nil, errors.New("unknown token")
}

type freshStamps struct{}

func (freshStamps) IsFresh(context.Context, string, string, string) (bool, bool, error) {
	return true, true, nil
}

func call(t *testing.T, srv, token, method, path string, body any, want int) map[string]any {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		reader = strings.NewReader(string(raw))
	}
	req, err := http.NewRequestWithContext(t.Context(), method, srv+"/api/v1/imports"+path, reader)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Command-Id", uuid.NewString())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if resp.StatusCode != want {
		t.Fatalf("%s %s: status %d want %d: %s", method, path, resp.StatusCode, want, raw)
	}
	out := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
	}
	return out
}

func items(page map[string]any) []map[string]any {
	list, _ := page["items"].([]any)
	out := make([]map[string]any, 0, len(list))
	for _, it := range list {
		m, _ := it.(map[string]any)
		out = append(out, m)
	}
	return out
}

// A workbook's held rows reach the log and the inbox from the chunk events; a member reads them, edits
// one and dismisses it, and another company sees none of it.
func TestImports_HeldRowsAreListedEditedAndDismissed(t *testing.T) {
	t.Parallel()
	pool := sharedPG.Pool(t)
	tx := pg.NewTransactor(pool)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	tokens := fakeTokens{}
	member := func(tenantID uuid.UUID) string {
		id, admin := uuid.NewString(), 10
		tokens[id] = &tokenclaims.Claims{
			RegisteredClaims: jwtv5.RegisteredClaims{Subject: uuid.NewString()},
			TenantID:         tenantID.String(), TenantSlug: "acme", MembershipID: id,
			Permissions: []string{permission.IdentityPermissions.Inventory.Catalog.Import}, Rank: &admin,
			SecurityStamp: "stamp", FamilyID: uuid.NewString(),
		}
		return id
	}
	tenantID := uuid.New()
	owner, stranger := member(tenantID), member(uuid.New())

	mux := http.NewServeMux()
	importsports.AddRoutes(mux, log, service.NewApplication(pool, tx, time.Now), tokens, freshStamps{})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	handlers := service.NewEventHandlers(pool, tx, time.Now, log)
	deliver := func(event any) {
		t.Helper()
		for _, h := range handlers {
			if reflect.TypeOf(h.NewEvent()) == reflect.TypeOf(event) {
				if err := h.Handle(tenancy.WithID(t.Context(), tenancy.ID(tenantID.String())), event); err != nil {
					t.Fatalf("%s: %v", h.HandlerName(), err)
				}
				return
			}
		}
		t.Fatalf("no handler for %T", event)
	}

	products, batches := uuid.New(), uuid.New()
	parent := &bulkimport.Ref{Kind: bulkimport.KindProducts, SourceKey: "P9"}
	facts := func(importID uuid.UUID, kind bulkimport.Kind, hold bulkimport.Held) bulkimport.ChunkFacts {
		return bulkimport.ChunkFacts{ImportID: importID, ChunkID: uuid.New(), Kind: kind, FileName: "stock.xlsx",
			ActorMembershipID: uuid.MustParse(owner), Failed: 1, LastChunk: true, At: time.Now().UTC(), Holds: []bulkimport.Held{hold}}
	}
	deliver(&inventoryevents.ProductsImportedV1{TenantIDClaim: tenantID, ChunkFacts: facts(products, bulkimport.KindProducts,
		bulkimport.Held{SourceKey: "P9", Payload: json.RawMessage(`{"source_key":"P9","name":""}`),
			Reasons: []bulkimport.Reason{{Code: bulkimport.CodeInvalid, Field: "name"}}})})
	deliver(&inventoryevents.BatchesImportedV1{TenantIDClaim: tenantID, ChunkFacts: facts(batches, bulkimport.KindBatches,
		bulkimport.Held{SourceKey: "B1", WaitingFor: parent, Payload: json.RawMessage(`{"source_key":"B1","product_key":"P9"}`),
			Reasons: []bulkimport.Reason{{Code: bulkimport.CodeWaitingFor, Field: "product_key", Ref: parent}}})})

	if got, _ := call(t, srv.URL, owner, http.MethodGet, "?kind=products", nil, http.StatusOK)["imports"].([]any); len(got) != 1 {
		t.Fatalf("the log = %v, want the products line", got)
	}
	call(t, srv.URL, owner, http.MethodGet, "/"+batches.String(), nil, http.StatusOK)

	open := items(call(t, srv.URL, owner, http.MethodGet, "/inbox?kind=products&import_id="+products.String(), nil, http.StatusOK))
	if len(open) != 1 || open[0]["source_key"] != "P9" || open[0]["status"] != "open" {
		t.Fatalf("inbox = %v, want the open P9", open)
	}
	row := "/inbox/" + open[0]["id"].(string)
	if children, _ := call(t, srv.URL, owner, http.MethodGet, row, nil, http.StatusOK)["waiting_children"].([]any); len(children) != 1 {
		t.Fatalf("P9 children = %v, want B1 waiting", children)
	}

	edit := map[string]any{"version": open[0]["version"], "payload": map[string]string{"source_key": "P9", "name": "NEMOCIN 500"}}
	edited := call(t, srv.URL, owner, http.MethodPatch, row, edit, http.StatusOK)
	if edited["status"] != "open" || edited["version"] == open[0]["version"] {
		t.Fatalf("edited P9 = %v, want it open at the next version", edited)
	}

	dismiss := map[string]any{"version": edited["version"], "reason": "Discontinued"}
	if got := items(call(t, srv.URL, stranger, http.MethodGet, "/inbox?import_id="+products.String(), nil, http.StatusOK)); len(got) != 0 {
		t.Fatalf("another company's inbox = %v, want empty", got)
	}
	call(t, srv.URL, stranger, http.MethodGet, row, nil, http.StatusNotFound)
	call(t, srv.URL, stranger, http.MethodPatch, row, edit, http.StatusNotFound)
	call(t, srv.URL, stranger, http.MethodPost, row+"/dismiss", dismiss, http.StatusNotFound)

	call(t, srv.URL, owner, http.MethodPost, row+"/dismiss", dismiss, http.StatusOK)
	if got := call(t, srv.URL, owner, http.MethodGet, row, nil, http.StatusOK); got["status"] != "dismissed" {
		t.Fatalf("P9 = %v, want dismissed", got)
	}
}
