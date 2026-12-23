//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); no goroutines.
//
// arch-test:no-synctest — HTTP round trips and Postgres on the real clock.
//

package ports_test

import (
	"encoding/json"
	"github.com/google/go-cmp/cmp"
	tsdb "github.com/leadkart/leadkart-go/internal/common/testsupport/db"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	inventoryports "github.com/leadkart/leadkart-go/internal/inventory/ports"
)

// PATCH /api/v1/inventory/batches/{batchId} through the real mux (final review I4): it fills the
// printed fields an import left missing, fill-only.
func TestHTTP_BatchFill_FillsWhatTheImportLeftMissingOnce(t *testing.T) {
	t.Parallel()
	fx, _ := hosttest.NewHTTPChainFixture(t, nil)
	c := hosttest.CatalogClient{F: fx, Owner: fx.RegisterAndLogin(t, "batchfill")}
	importID := uuid.New()
	c.Products(t, importID, inventorycommand.ImportProductRow{Key: "1001", Name: "NEMOCIN 500 INJ", HSNCode: "3004", DosageForm: "Injection", PackSize: "1 vial"})
	landed := c.Batches(t, importID, inventorycommand.ImportBatchRow{Key: "B1", ProductKey: "1001", BatchNumber: "NB1", ManufacturerName: "Medisun Labs"})
	hosttest.WantCatalogStates(t, "batch", landed, bulkimport.StateIncomplete)
	path := "/api/v1/inventory/batches/" + landed[0].ID
	patch := func(body any) hosttest.HttpResp {
		t.Helper()
		return c.F.AuthedJSON(t, http.MethodPatch, path, c.Owner.AccessToken, body)
	}
	get := func() inventoryports.BatchDto {
		t.Helper()
		r := c.F.AuthedJSON(t, http.MethodGet, path, c.Owner.AccessToken, nil)
		c.F.WantStatus(t, "GET batch", r, http.StatusOK)
		return hosttest.DecodeInto[inventoryports.BatchDto](t, r.Body)
	}
	before := get()

	// 200: the batch as its GET (ADR 0074), the filled fields set, the version moved
	expiry, mrp := "2099-03", int64(12050)
	r := patch(inventoryports.FillBatchRequest{Expiry: &expiry, MRPPaise: &mrp})
	c.F.WantStatus(t, "fill", r, http.StatusOK)
	filled := hosttest.DecodeInto[inventoryports.BatchDto](t, r.Body)
	if filled.ExpiryMonth == nil || *filled.ExpiryMonth != expiry || filled.MRPPaise == nil || *filled.MRPPaise != mrp || filled.Version <= before.Version {
		t.Fatalf("filled = %s, want expiry %s, mrp %d and a new version", r.Body, expiry, mrp)
	}
	if after := get(); !cmp.Equal(after, filled) {
		t.Fatalf("the answer is not the batch as its GET:\nanswer %+v\nGET    %+v", filled, after)
	}

	// the same value again changes nothing
	r = patch(inventoryports.FillBatchRequest{MRPPaise: &mrp})
	c.F.WantStatus(t, "same value again", r, http.StatusOK)
	if again := hosttest.DecodeInto[inventoryports.BatchDto](t, r.Body); again.Version != filled.Version {
		t.Fatalf("the same value moved the version %d -> %d", filled.Version, again.Version)
	}

	// 422 field_already_set: fill-only, a set field is never rewritten
	other := "Another Labs"
	r = patch(inventoryports.FillBatchRequest{ManufacturerName: &other})
	c.F.WantStatus(t, "rewrite a set field", r, http.StatusUnprocessableEntity)
	var refused struct {
		Error  string              `json:"error"`
		Errors map[string][]string `json:"errors"`
	}
	if err := json.Unmarshal(r.Body, &refused); err != nil || refused.Error != "field_already_set" ||
		!cmp.Equal(refused.Errors, map[string][]string{"manufacturer_name": {"field_already_set"}}) {
		t.Fatalf("rewrite = %s, want 422 field_already_set on manufacturer_name", r.Body)
	}

	// 404: no such batch in this company
	r = c.F.AuthedJSON(t, http.MethodPatch, "/api/v1/inventory/batches/"+uuid.NewString(), c.Owner.AccessToken, inventoryports.FillBatchRequest{MRPPaise: &mrp})
	if r.Status != http.StatusNotFound || hosttest.ErrorCode(t, r.Body) != inventoryports.ErrCodeNotFound {
		t.Fatalf("unknown batch = %d %s, want 404 not_found", r.Status, r.Body)
	}

	// 409: the version-guarded write changes no row (a write that lost a race), nothing is filled
	// a trigger that skips every update: the version-guarded write changes no row, the answer a write that lost a race gets
	hosttest.OwnerDo(t, c.F.Pool, func(conn *pgx.Conn) error {
		q := tsdb.New(conn)
		if err := q.CreateSkipBatchUpdateFunction(t.Context()); err != nil {
			return err
		}
		return q.CreateSkipBatchUpdateTrigger(t.Context())
	})
	price := int64(8000)
	r = patch(inventoryports.FillBatchRequest{PurchasePricePaise: &price})
	hosttest.OwnerDo(t, c.F.Pool, func(conn *pgx.Conn) error {
		return tsdb.New(conn).DropSkipBatchUpdateFunction(t.Context())
	})
	if r.Status != http.StatusConflict || hosttest.ErrorCode(t, r.Body) != inventoryports.ErrCodeConcurrencyConflict {
		t.Fatalf("a lost race = %d %s, want 409 concurrency_conflict", r.Status, r.Body)
	}
	if b := get(); b.PurchasePricePaise != nil || b.Version != filled.Version {
		t.Fatalf("after the 409: purchase price %v, version %d; want nothing written", b.PurchasePricePaise, b.Version)
	}
}
