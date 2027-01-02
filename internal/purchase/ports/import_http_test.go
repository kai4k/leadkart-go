package ports_test

import (
	"context"
	"encoding/json"
	jwtv5 "github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/purchase/app"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill/billtest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable/openingpayabletest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier/suppliertest"
	"github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
	"github.com/leadkart/leadkart-go/internal/purchase/ports"
	"github.com/stretchr/testify/require"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type passThrough struct{}

func (passThrough) WithinTenantTx(ctx context.Context, _ tenancy.ID, fn func(context.Context) error) error {
	return fn(ctx)
}

// LockMoney is the supplier's money lock of a write with no real transaction: nothing to wait for.
func (passThrough) LockMoney(context.Context, tenancy.ID, string) error { return nil }

type noEvents struct{}

func (noEvents) EnqueueInTx(context.Context, ...integrationevents.Event) error { return nil }

type heldRows map[uuid.UUID]bulkimport.HeldRowView

func (h heldRows) HeldRow(_ context.Context, _ tenancy.ID, id uuid.UUID) (bulkimport.HeldRowView, error) {
	if v, ok := h[id]; ok {
		return v, nil
	}
	return bulkimport.HeldRowView{}, bulkimport.ErrHeldRowNotFound
}

// retryRig is Purchase's two kinds over fakes, with the member of permVerifier's token (admin tier).
type retryRig struct {
	mux       *http.ServeMux
	held      heldRows
	suppliers *suppliertest.FakeRepository
}

func newRetryRig(t *testing.T) *retryRig {
	t.Helper()
	r := &retryRig{held: heldRows{}, suppliers: suppliertest.NewFakeRepository()}
	now := func() time.Time { return time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC) }
	sup := command.NewImportSuppliersHandler(passThrough{}, r.suppliers, r.held, noEvents{}, now,
		func() supplier.ID { return supplier.ID(ids.NewV7().String()) }, uuid.New)
	pay := command.NewImportOpeningPayablesHandler(passThrough{}, passThrough{}, openingpayabletest.NewFakeRepository(), billtest.NewFakeRepository(), r.suppliers, r.held, noEvents{}, now,
		func() openingpayable.ID { return openingpayable.ID(ids.NewV7().String()) }, uuid.New)
	r.mux = http.NewServeMux()
	ports.AddBulkRoutes(r.mux, slog.New(slog.NewTextHandler(io.Discard, nil)),
		app.Application{Commands: app.Commands{ImportSuppliers: &sup, ImportOpeningPayables: &pay}}, openBudget{},
		permVerifier{perms: []string{permission.IdentityPermissions.Purchase.Suppliers.Import}}, stubStampValidator{})
	return r
}

// hold puts a row of kind in the fake inbox, open at version 4.
func (r *retryRig) hold(kind bulkimport.Kind, row any) (id uuid.UUID) {
	payload, err := json.Marshal(row)
	if err != nil {
		panic(err)
	}
	id = uuid.New()
	r.held[id] = bulkimport.HeldRowView{RowID: id, ImportID: uuid.New(), Kind: kind, Payload: payload, Version: 4, Open: true}
	return id
}

func (r *retryRig) post(t *testing.T, path, body string, commandID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer t")
	if commandID != "" {
		req.Header.Set("X-Command-Id", commandID)
	}
	rec := httptest.NewRecorder()
	r.mux.ServeHTTP(rec, req)
	return rec
}

func retryBody(row uuid.UUID, version int) string {
	b, _ := json.Marshal(map[string]any{"row_id": row, "version": version})
	return string(b)
}

const suppliersRetry = "/api/v1/purchase/suppliers/bulk/retry"

// The retry answers 200 {import_id, row_id, result}: the row as it landed, under the import that held it.
func TestPurchaseHTTP_RetryAnswersTheLandedRow(t *testing.T) {
	t.Parallel()
	r := newRetryRig(t)
	row := r.hold(bulkimport.KindSuppliers, command.ImportSupplierRow{Key: "S1", Name: "Retry Co", Kind: "Packing", State: "27"})
	rec := r.post(t, suppliersRetry, retryBody(row, 4), uuid.NewString())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var got struct {
		ImportID string `json:"import_id"`
		RowID    string `json:"row_id"`
		Result   struct {
			State     string `json:"state"`
			ID        string `json:"id"`
			SourceKey string `json:"source_key"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, r.held[row].ImportID.String(), got.ImportID)
	require.Equal(t, row.String(), got.RowID)
	require.Equal(t, "created", got.Result.State)
	require.Equal(t, "S1", got.Result.SourceKey)
	require.NotEmpty(t, got.Result.ID)
	require.Len(t, r.suppliers.Suppliers, 1)

	pay := r.hold(bulkimport.KindOpeningPayables, command.ImportOpeningPayableRow{Key: "B1", PartyKey: "NOBODY", BillNumber: "1", BillDate: "2026-10-01", OpenAmount: "10"})
	rec = r.post(t, "/api/v1/purchase/opening-payables/bulk/retry", retryBody(pay, 4), uuid.NewString())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), `"state":"to_fix"`, "a row still waiting for its supplier answers to_fix")
	require.Contains(t, rec.Body.String(), `"waiting_for"`)
}

// A retry is a write: without X-Command-Id it is refused before any row is read.
func TestPurchaseHTTP_RetryNeedsACommandID(t *testing.T) {
	t.Parallel()
	r := newRetryRig(t)
	row := r.hold(bulkimport.KindSuppliers, command.ImportSupplierRow{Key: "S1", Name: "Retry Co", Kind: "Packing", State: "27"})
	rec := r.post(t, suppliersRetry, retryBody(row, 4), "")
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "command_id_required")
	require.Empty(t, r.suppliers.Suppliers)
}

// The retry of a kind never reveals another kind's rows, nor a row nobody holds; a stale or closed row, a
// payload that is no row and a body that is no retry each have their own answer.
func TestPurchaseHTTP_RetryOfAnotherKindIsNotFound(t *testing.T) {
	t.Parallel()
	r := newRetryRig(t)
	product := r.hold(bulkimport.KindProducts, map[string]string{"source_key": "P1", "name": "Tablet"})
	for name, tc := range map[string]struct {
		body string
		want int
		code string
	}{
		"another kind's row": {retryBody(product, 4), http.StatusNotFound, "inbox_row_not_found"},
		"no such row":        {retryBody(uuid.New(), 4), http.StatusNotFound, "inbox_row_not_found"},
		"no body":            {``, http.StatusBadRequest, "import_request_invalid"},
		"no version":         {`{"row_id":"` + uuid.NewString() + `"}`, http.StatusBadRequest, "import_request_invalid"},
		"an unknown member":  {`{"row_id":"` + uuid.NewString() + `","version":1,"x":1}`, http.StatusBadRequest, "import_request_invalid"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec := r.post(t, suppliersRetry, tc.body, uuid.NewString())
			require.Equal(t, tc.want, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), tc.code)
		})
	}

	moved := r.hold(bulkimport.KindSuppliers, command.ImportSupplierRow{Key: "S2", Name: "Moved Co", Kind: "Packing", State: "27"})
	rec := r.post(t, suppliersRetry, retryBody(moved, 3), uuid.NewString())
	require.Equal(t, http.StatusConflict, rec.Code)
	require.Contains(t, rec.Body.String(), "version_conflict")

	closed := r.held[moved]
	closed.Open = false
	r.held[moved] = closed
	rec = r.post(t, suppliersRetry, retryBody(moved, 4), uuid.NewString())
	require.Equal(t, http.StatusConflict, rec.Code)
	require.Contains(t, rec.Body.String(), "inbox_row_closed")

	bad := r.hold(bulkimport.KindSuppliers, map[string]string{"source_key": "S3", "colour": "red"})
	rec = r.post(t, suppliersRetry, retryBody(bad, 4), uuid.NewString())
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	require.Contains(t, rec.Body.String(), "inbox_payload_invalid")
	require.Contains(t, rec.Body.String(), "unknown_field", "errors names the member at fault")
}

type stubVerifier struct{}

func (stubVerifier) Verify(string) (*jwt.Claims, error) { return &jwt.Claims{}, nil }

type stubStampValidator struct{}

func (stubStampValidator) IsFresh(context.Context, string, string, string) (bool, bool, error) {
	return true, true, nil
}

// The supplier import is served only once the composition root wires it (its command): a
// Purchase app without it has no such route, so the request is a 404, never a nil handler's 500 (the
// rule every per-row kind follows).
func TestRoutes_TheSupplierImportIsServedOnlyWhenWired(t *testing.T) {
	t.Parallel()
	const route = "/api/v1/purchase/suppliers/bulk"
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, mode := range []struct {
		name string
		a    app.Application
		want string
	}{
		{"unwired", app.Application{}, ""},
		{"wired", app.Application{Commands: app.Commands{ImportSuppliers: &command.ImportSuppliersHandler{}}}, "POST " + route},
	} {
		mux := http.NewServeMux()
		ports.AddBulkRoutes(mux, log, mode.a, openBudget{}, stubVerifier{}, stubStampValidator{})
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, route, nil)
		if _, pattern := mux.Handler(req); pattern != mode.want {
			t.Errorf("%s: POST %s matches %q, want %q", mode.name, route, pattern, mode.want)
		}
	}
}

// openBudget is the company bulk budget of a test that is not about budgets: every chunk allowed.
type openBudget struct{}

func (openBudget) Allow(string) (bool, time.Duration) { return true, 0 }

// permVerifier verifies every token as a member holding exactly perms.
type permVerifier struct{ perms []string }

func (v permVerifier) Verify(string) (*jwt.Claims, error) {
	rank := int(authority.RankAdmin)
	return &jwt.Claims{TenantID: "0193a1b2-0000-7000-8000-0000000000aa", MembershipID: "0193a1b2-0000-7000-8000-0000000000dd",
		SecurityStamp: "s", FamilyID: "f", Permissions: v.perms, Rank: &rank, RegisteredClaims: jwtv5.RegisteredClaims{Subject: "0193a1b2-0000-7000-8000-0000000000ee"}}, nil
}

// The opening payables are a supplier import's second sheet: the route is gated by the suppliers import
// permission (there is no opening-payables permission of its own), and is served only once wired.
func TestPurchaseHTTP_OpeningPayablesBulkNeedsSuppliersImport(t *testing.T) {
	t.Parallel()
	const route = "/api/v1/purchase/opening-payables/bulk"
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	wired := app.Application{Commands: app.Commands{ImportOpeningPayables: &command.ImportOpeningPayablesHandler{}}}

	unwired := http.NewServeMux()
	ports.AddBulkRoutes(unwired, log, app.Application{}, openBudget{}, stubVerifier{}, stubStampValidator{})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, route, strings.NewReader("{}"))
	_, pattern := unwired.Handler(req)
	require.Empty(t, pattern, "an unwired Purchase serves no such route")

	for name, tc := range map[string]struct {
		perms []string
		want  int
	}{
		"no permission":         {nil, http.StatusForbidden},
		"suppliers manage only": {[]string{permission.IdentityPermissions.Purchase.Suppliers.Manage}, http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mux := http.NewServeMux()
			ports.AddBulkRoutes(mux, log, wired, openBudget{}, permVerifier{perms: tc.perms}, stubStampValidator{})
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, route, strings.NewReader("{}"))
			req.Header.Set("Authorization", "Bearer t")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			require.Equal(t, tc.want, rec.Code, rec.Body.String())
		})
	}

	mux := http.NewServeMux()
	ports.AddBulkRoutes(mux, log, wired, openBudget{}, permVerifier{perms: []string{permission.IdentityPermissions.Purchase.Suppliers.Import}}, stubStampValidator{})
	req = httptest.NewRequestWithContext(t.Context(), http.MethodPost, route, strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer t")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	require.Equal(t, http.StatusBadRequest, rec.Code, "past the gate, the empty chunk is the contract's 400: %s", rec.Body.String())
	require.Contains(t, rec.Body.String(), "import_request_invalid")
}
