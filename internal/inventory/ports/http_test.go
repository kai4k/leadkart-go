package ports

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pagination/bindtest"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/inventory/app"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch/batchtest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	"github.com/stretchr/testify/require"
)

func importRequest(t *testing.T, method, target, body, tid string, perms ...string) *http.Request {
	t.Helper()
	c := &jwt.Claims{MembershipID: uuid.NewString(), TenantID: tid, TenantSlug: "acme", Permissions: perms}
	ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tid))
	return httptest.NewRequestWithContext(ctx, method, target, strings.NewReader(body))
}

func discardLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestInventoryHTTP_MissingFilterRefusesAnUnknownField(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"/?missing=colour", "/?missing=batch.colour", "/?missing=batch.", "/?missing=batch.hsn_code"} {
		rec := httptest.NewRecorder()
		handleListProducts(discardLog(), app.Application{}).ServeHTTP(rec, importRequest(t, http.MethodGet, target, "", uuid.NewString()))
		require.Equal(t, http.StatusBadRequest, rec.Code, target)
		var p struct{ Error string }
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
		require.Equal(t, "invalid_missing_filter", p.Error, target)
	}
}

func TestInventoryHTTP_PatchBatchIsFillOnly(t *testing.T) {
	t.Parallel()
	tid := uuid.NewString()
	repo := batchtest.NewFakeRepository()
	b, err := batch.NewImported(batch.ID(uuid.NewString()), product.ID(uuid.NewString()), tenancy.ID(tid), "", uuid.New(),
		bulkimport.Origin{ImportID: uuid.New(), SourceKey: "k"}, batch.ImportSpec{BatchNumber: "NB24"}, time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), b))
	window := policytest.Default()
	clock := func() time.Time { return time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC) }
	a := app.Application{
		Commands: app.Commands{FillBatch: command.NewFillBatchHandler(repo, window, clock)},
		Queries:  app.Queries{GetBatch: query.NewGetBatchHandler(repo, window, clock)},
	}
	manage, read := permission.IdentityPermissions.Inventory.Stock.Manage, permission.IdentityPermissions.Inventory.Stock.Read
	patch := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		r := importRequest(t, http.MethodPatch, "/", body, tid, manage, read)
		r.SetPathValue("batchId", b.ID().String())
		handleFillBatch(discardLog(), a).ServeHTTP(rec, r)
		return rec
	}

	rec := patch(`{"expiry":"2030-05"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var dto BatchDto
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &dto))
	require.Equal(t, b.ID().String(), dto.ID)
	require.NotNil(t, dto.ExpiryMonth)
	require.Equal(t, "2030-05", *dto.ExpiryMonth)
	require.NotContains(t, gapFields(dto.MissingFields), "expiry_date")
	require.True(t, dto.Incomplete, "the MRP and the rest are still missing")

	rec = patch(`{"expiry":"2031-01"}`)
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	var p struct {
		Error  string
		Errors map[string][]string
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
	require.Equal(t, "field_already_set", p.Error)
	require.Equal(t, map[string][]string{"expiry": {"field_already_set"}}, p.Errors)

	require.Equal(t, http.StatusOK, patch(`{"expiry":"2030-05"}`).Code, "the same value again is a no-op")
	require.Equal(t, http.StatusUnprocessableEntity, patch(`{"expiry":"2030-5"}`).Code, "not a YYYY-MM month")

	rec = patch(`{"manufacture_date":"2026-12-10T00:00:00Z"}`)
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	p.Errors = nil
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
	require.Equal(t, map[string][]string{"manufacture_date": {"in_future"}}, p.Errors, "after the business day, as create")
}

func TestProductDto_CarriesMissingFields(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		missing []string
		want    string
	}{
		{nil, `[]`},
		{[]string{"pack_size", "hsn_code"}, `[{"field":"pack_size","blocks":[]},{"field":"hsn_code","blocks":["quoting","invoicing"]}]`},
	} {
		raw, err := json.Marshal(productViewToDto(query.ProductView{MissingFields: c.missing}))
		require.NoError(t, err)
		var got map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(raw, &got))
		require.JSONEq(t, c.want, string(got["missing_fields"]))
		require.JSONEq(t, map[bool]string{true: "true", false: "false"}[len(c.missing) > 0], string(got["incomplete"]))
		for _, nullable := range []string{"dosage_form", "pack_size", "hsn_code", "gst_rate_bps", "gst_rate_id", "own_brand"} {
			require.JSONEq(t, "null", string(got[nullable]), nullable)
		}
	}
}

func TestBatchDto_CarriesMissingFields(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(batchViewToDto(t.Context(), query.BatchView{MissingFields: []string{"expiry_date"}}))
	require.NoError(t, err)
	var got map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &got))
	require.JSONEq(t, `[{"field":"expiry_date","blocks":["selling"]}]`, string(got["missing_fields"]))
	require.JSONEq(t, "true", string(got["incomplete"]))
	for _, nullable := range []string{"batch_number", "manufacture_date", "expiry_month", "expiry_date", "manufacturer_name", "manufacturing_licence_number",
		"mrp_paise", "supplier_id", "last_sellable_day", "source_key", "opening_stock_pending"} {
		require.JSONEq(t, "null", string(got[nullable]), nullable)
	}
}

// A fill takes the caller's right to read purchase prices into account: without it the stored price
// is refused like a wrong guess.
func TestInventoryHTTP_PatchBatchNeverConfirmsAHiddenPrice(t *testing.T) {
	t.Parallel()
	tid := uuid.NewString()
	repo := batchtest.NewFakeRepository()
	clock := func() time.Time { return time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC) }
	paid := int64(150)
	b, err := batch.NewImported(batch.ID(uuid.NewString()), product.ID(uuid.NewString()), tenancy.ID(tid), "", uuid.New(),
		bulkimport.Origin{ImportID: uuid.New(), SourceKey: "k"}, batch.ImportSpec{BatchNumber: "NB24", PurchasePricePaise: &paid}, clock())
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), b))
	a := app.Application{
		Commands: app.Commands{FillBatch: command.NewFillBatchHandler(repo, policytest.Default(), clock)},
		Queries:  app.Queries{GetBatch: query.NewGetBatchHandler(repo, policytest.Default(), clock)},
	}
	patch := func(body string, perms ...string) int {
		rec := httptest.NewRecorder()
		r := importRequest(t, http.MethodPatch, "/", body, tid, perms...)
		r.SetPathValue("batchId", b.ID().String())
		handleFillBatch(discardLog(), a).ServeHTTP(rec, r)
		return rec.Code
	}
	manage := permission.IdentityPermissions.Inventory.Stock.Manage
	require.Equal(t, http.StatusUnprocessableEntity, patch(`{"purchase_price_paise":150}`, manage))
	require.Equal(t, http.StatusUnprocessableEntity, patch(`{"purchase_price_paise":151}`, manage))
	require.Equal(t, http.StatusNoContent, patch(`{"purchase_price_paise":150}`, manage, permission.IdentityPermissions.Purchase.Bills.Read), "no read permission, so no body")
}

// An imported batch names its row (its name while it has no number, review M-2) and the opening stock it
// could not take in (review I-1).
func TestBatchDto_CarriesItsSourceKeyAndUncountedOpeningStock(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(batchViewToDto(t.Context(), query.BatchView{SourceKey: "P0001||2027-03|120.5", OpeningStockPending: "196.9", MissingFields: []string{"opening_stock"}}))
	require.NoError(t, err)
	var got map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &got))
	require.JSONEq(t, `"P0001||2027-03|120.5"`, string(got["source_key"]))
	require.JSONEq(t, `"196.9"`, string(got["opening_stock_pending"]))
	require.JSONEq(t, `[{"field":"opening_stock","blocks":[]}]`, string(got["missing_fields"]))
}

// What the company paid for a batch reaches only a caller who reads purchase bills: absent otherwise.
func TestBatchDto_PurchasePriceNeedsPurchaseBillsRead(t *testing.T) {
	t.Parallel()
	paid := int64(18000)
	for perm, want := range map[string]bool{permission.IdentityPermissions.Purchase.Bills.Read: true, permission.IdentityPermissions.Inventory.Stock.Manage: false} {
		tid := uuid.NewString()
		ctx := authn.WithClaims(t.Context(), &jwt.Claims{MembershipID: uuid.NewString(), TenantID: tid, Permissions: []string{perm}})
		raw, err := json.Marshal(batchViewToDto(ctx, query.BatchView{PurchasePricePaise: &paid}))
		require.NoError(t, err)
		require.Equal(t, want, strings.Contains(string(raw), `"purchase_price_paise":18000`), perm)
		require.Equal(t, want, strings.Contains(string(raw), "purchase_price_paise"), perm)
	}
}

func gapFields(gaps []completeness.Gap) []string {
	out := make([]string, 0, len(gaps))
	for _, g := range gaps {
		out = append(out, g.Field)
	}
	return out
}

// The batch edit sets a number the import left missing, once; a number another batch of the
// product has answers 409, as create does; a batch that has one refuses another.
func TestInventoryHTTP_PatchBatchSetsAMissingNumber(t *testing.T) {
	t.Parallel()
	tid := uuid.NewString()
	repo := batchtest.NewFakeRepository()
	pid := product.ID(uuid.NewString())
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	numbered, err := batch.NewImported(batch.ID(uuid.NewString()), pid, tenancy.ID(tid), "", uuid.New(),
		bulkimport.Origin{ImportID: uuid.New(), SourceKey: "k1"}, batch.ImportSpec{BatchNumber: "NB1"}, at)
	require.NoError(t, err)
	numberless, err := batch.NewImported(batch.ID(uuid.NewString()), pid, tenancy.ID(tid), "", uuid.New(),
		bulkimport.Origin{ImportID: uuid.New(), SourceKey: "k2"}, batch.ImportSpec{}, at)
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), numbered))
	require.NoError(t, repo.Add(t.Context(), numberless))
	window := policytest.Default()
	clock := func() time.Time { return at }
	a := app.Application{
		Commands: app.Commands{FillBatch: command.NewFillBatchHandler(repo, window, clock)},
		Queries:  app.Queries{GetBatch: query.NewGetBatchHandler(repo, window, clock)},
	}
	manage, read := permission.IdentityPermissions.Inventory.Stock.Manage, permission.IdentityPermissions.Inventory.Stock.Read
	patch := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		r := importRequest(t, http.MethodPatch, "/", body, tid, manage, read)
		r.SetPathValue("batchId", numberless.ID().String())
		handleFillBatch(discardLog(), a).ServeHTTP(rec, r)
		return rec
	}

	rec := patch(`{"batch_number":"NB1"}`)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	var p struct {
		Error  string
		Errors map[string][]string
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
	require.Equal(t, "already_exists", p.Error)
	require.Equal(t, map[string][]string{"batch_number": {"already_exists"}}, p.Errors, "the clash names its field")
	p.Errors = nil

	rec = patch(`{"batch_number":" NB2 "}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var dto BatchDto
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &dto))
	require.NotNil(t, dto.BatchNumber)
	require.Equal(t, "NB2", *dto.BatchNumber)
	require.NotContains(t, gapFields(dto.MissingFields), "batch_number")

	rec = patch(`{"batch_number":"NB3"}`)
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
	require.Equal(t, "field_already_set", p.Error)
}

// movementsReader is a product whose ledger holds three movements.
type movementsReader struct{}

func (movementsReader) ProductExists(context.Context, tenancy.ID, product.ID) (bool, error) {
	return true, nil
}

func (movementsReader) ListProductMovements(context.Context, tenancy.ID, product.ID, batch.MovementType, pagination.Cursor, int) ([]query.ProductMovementView, error) {
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	rows := make([]query.ProductMovementView, 3)
	for i := range rows {
		rows[i] = query.ProductMovementView{MovementView: query.MovementView{ID: uuid.NewString(), OccurredAt: at.Add(-time.Duration(i) * time.Hour)}}
	}
	return rows, nil
}

func (movementsReader) UndoneMovements(context.Context, tenancy.ID, []string) (map[string]bool, error) {
	return map[string]bool{}, nil
}

// LF-SB-2: every list binds its cursors to its key and the caller's tenant, so one of another tenant or another list is 400 invalid_cursor.
func TestListProductMovements_RefusesACursorOfAnotherTenantOrList(t *testing.T) {
	t.Parallel()
	mine := uuid.NewString()
	a := app.Application{Queries: app.Queries{ListProductMovementsPage: query.NewListProductMovementsPageHandler(movementsReader{}, movementsReader{})}}
	h := handleListProductMovements(slog.New(slog.NewTextHandler(io.Discard, nil)), a)
	get := func(cursor string) *httptest.ResponseRecorder {
		ctx := tenancy.WithID(t.Context(), tenancy.ID(mine))
		r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/?page_size=1&cursor="+url.QueryEscape(cursor), http.NoBody)
		r.SetPathValue("productId", uuid.NewString())
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	bindtest.ForTenant(t, pagination.ListInventoryProductMoves, mine,
		func(t *testing.T) string { return bindtest.NextCursor(t, get("")) },
		func(t *testing.T, b pagination.Binding) string {
			token, err := pagination.Encode(pagination.Cursor{SortValue: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC), ID: uuid.NewString()}, b)
			require.NoError(t, err)
			return token
		},
		get)
}

// Path ids go through the one canonical-id function: any valid spelling parses
// to the same UUID; a padded, wrapped or nil id is a 400 (uuid.Parse alone
// accepts " <uuid> " because it strips the first and last byte of 38 characters).
func TestParsePathUUID_Canonical(t *testing.T) {
	t.Parallel()
	const canon = "0190a000-0000-7000-8000-0000000000ab"
	for _, in := range []string{canon, "0190A000-0000-7000-8000-0000000000AB", "urn:uuid:" + canon, "{" + canon + "}"} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		r.SetPathValue("productId", in)
		got, ok := parsePathUUID(httptest.NewRecorder(), r, "productId")
		if !ok || got.String() != canon {
			t.Errorf("parsePathUUID(%q) = %v, %v; want %q, true", in, got, ok, canon)
		}
	}
	for _, in := range []string{" " + canon + " ", " " + canon, canon + "\n", "x" + canon + "y", "00000000-0000-0000-0000-000000000000", ""} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		r.SetPathValue("productId", in)
		rec := httptest.NewRecorder()
		if _, ok := parsePathUUID(rec, r, "productId"); ok || rec.Code != http.StatusBadRequest {
			t.Errorf("parsePathUUID(%q): ok=%v status=%d, want false 400", in, ok, rec.Code)
		}
	}
}

// Reservation and release are the order saga's bookkeeping: the refusal comes before any command, so a zero
// application is enough.
// A write-off needs an approved request, so the direct route answers 409 before anything is read.
func TestInventoryHTTP_AWriteOffNeedsApproval(t *testing.T) {
	t.Parallel()
	a := app.Application{Commands: app.Commands{LogStockMovement: command.NewLogStockMovementHandler(nil, nil, nil, nil, time.Now,
		func() stockmovement.ID { return stockmovement.ID(uuid.NewString()) })}}
	r := importRequest(t, http.MethodPost, "/", `{"type":"write_off","quantity":1}`, uuid.NewString())
	r.SetPathValue("batchId", uuid.NewString())
	rec := httptest.NewRecorder()
	handleLogStockMovement(discardLog(), a).ServeHTTP(rec, r)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), ErrCodeApprovalRequired)
}

func TestInventoryHTTP_ThePublicMovementRouteRefusesTheSagasTypes(t *testing.T) {
	t.Parallel()
	for _, typ := range []string{"reservation", "release", "bogus", ""} {
		r := importRequest(t, http.MethodPost, "/", `{"type":"`+typ+`","quantity":1}`, uuid.NewString())
		r.SetPathValue("batchId", uuid.NewString())
		rec := httptest.NewRecorder()
		handleLogStockMovement(discardLog(), app.Application{}).ServeHTTP(rec, r)
		require.Equal(t, http.StatusUnprocessableEntity, rec.Code, typ)
		require.Contains(t, rec.Body.String(), ErrCodeInvalidMovementType, typ)
	}
}
