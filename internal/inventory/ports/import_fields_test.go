package ports

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/inventory/app"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch/batchtest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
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
	b, err := batch.NewImported(batch.ID(uuid.NewString()), product.ID(uuid.NewString()), tenant.ID(tid), "", uuid.New(),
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
	raw, err := json.Marshal(batchViewToDto(query.BatchView{MissingFields: []string{"expiry_date"}}))
	require.NoError(t, err)
	var got map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &got))
	require.JSONEq(t, `[{"field":"expiry_date","blocks":["selling"]}]`, string(got["missing_fields"]))
	require.JSONEq(t, "true", string(got["incomplete"]))
	for _, nullable := range []string{"manufacture_date", "expiry_month", "expiry_date", "manufacturer_name", "manufacturing_licence_number",
		"mrp_paise", "purchase_price_paise", "supplier_id", "last_sellable_day"} {
		require.JSONEq(t, "null", string(got[nullable]), nullable)
	}
}

func gapFields(gaps []completeness.Gap) []string {
	out := make([]string, 0, len(gaps))
	for _, g := range gaps {
		out = append(out, g.Field)
	}
	return out
}
