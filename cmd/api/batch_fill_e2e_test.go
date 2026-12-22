//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); no goroutines.
//
// arch-test:no-synctest — HTTP round trips and Postgres on the real clock.
//
// arch-test:raw-sql-reason — the 409 proof installs, as the database owner, a trigger that skips
// every update of inventory.batches: the version-guarded write then changes no row, the answer the
// repository gives a write that lost a race.

package main

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	inventoryports "github.com/leadkart/leadkart-go/internal/inventory/ports"
)

// PATCH /api/v1/inventory/batches/{batchId} through the real mux (final review I4): it fills the
// printed fields an import left missing, fill-only.
func TestE2E_BatchFill_FillsWhatTheImportLeftMissingOnce(t *testing.T) {
	t.Parallel()
	fx, _ := newE2EChainFixture(t, nil)
	c := catalogClient{f: fx, owner: fx.registerAndLogin(t, "batchfill")}
	importID := uuid.New()
	c.products(t, importID, inventorycommand.ImportProductRow{Key: "1001", Name: "NEMOCIN 500 INJ", HSNCode: "3004", DosageForm: "Injection", PackSize: "1 vial"})
	landed := c.batches(t, importID, inventorycommand.ImportBatchRow{Key: "B1", ProductKey: "1001", BatchNumber: "NB1", ManufacturerName: "Medisun Labs"})
	wantCatalogStates(t, "batch", landed, bulkimport.StateIncomplete)
	path := "/api/v1/inventory/batches/" + landed[0].ID
	patch := func(body any) httpResp {
		t.Helper()
		return c.f.authedJSON(t, http.MethodPatch, path, c.owner.AccessToken, body)
	}
	get := func() inventoryports.BatchDto {
		t.Helper()
		r := c.f.authedJSON(t, http.MethodGet, path, c.owner.AccessToken, nil)
		c.f.wantStatus(t, "GET batch", r, http.StatusOK)
		return decodeInto[inventoryports.BatchDto](t, r.body)
	}
	before := get()

	// 200: the batch as its GET (ADR 0074), the filled fields set, the version moved
	expiry, mrp := "2099-03", int64(12050)
	r := patch(inventoryports.FillBatchRequest{Expiry: &expiry, MRPPaise: &mrp})
	c.f.wantStatus(t, "fill", r, http.StatusOK)
	filled := decodeInto[inventoryports.BatchDto](t, r.body)
	if filled.ExpiryMonth == nil || *filled.ExpiryMonth != expiry || filled.MRPPaise == nil || *filled.MRPPaise != mrp || filled.Version <= before.Version {
		t.Fatalf("filled = %s, want expiry %s, mrp %d and a new version", r.body, expiry, mrp)
	}
	if after := get(); !reflect.DeepEqual(after, filled) {
		t.Fatalf("the answer is not the batch as its GET:\nanswer %+v\nGET    %+v", filled, after)
	}

	// the same value again changes nothing
	r = patch(inventoryports.FillBatchRequest{MRPPaise: &mrp})
	c.f.wantStatus(t, "same value again", r, http.StatusOK)
	if again := decodeInto[inventoryports.BatchDto](t, r.body); again.Version != filled.Version {
		t.Fatalf("the same value moved the version %d -> %d", filled.Version, again.Version)
	}

	// 422 field_already_set: fill-only, a set field is never rewritten
	other := "Another Labs"
	r = patch(inventoryports.FillBatchRequest{ManufacturerName: &other})
	c.f.wantStatus(t, "rewrite a set field", r, http.StatusUnprocessableEntity)
	var refused struct {
		Error  string              `json:"error"`
		Errors map[string][]string `json:"errors"`
	}
	if err := json.Unmarshal(r.body, &refused); err != nil || refused.Error != "field_already_set" ||
		!reflect.DeepEqual(refused.Errors, map[string][]string{"manufacturer_name": {"field_already_set"}}) {
		t.Fatalf("rewrite = %s, want 422 field_already_set on manufacturer_name", r.body)
	}

	// 404: no such batch in this company
	r = c.f.authedJSON(t, http.MethodPatch, "/api/v1/inventory/batches/"+uuid.NewString(), c.owner.AccessToken, inventoryports.FillBatchRequest{MRPPaise: &mrp})
	if r.status != http.StatusNotFound || errorCode(t, r.body) != inventoryports.ErrCodeNotFound {
		t.Fatalf("unknown batch = %d %s, want 404 not_found", r.status, r.body)
	}

	// 409: the version-guarded write changes no row (a write that lost a race), nothing is filled
	ownerDo(t, c.f.Pool, func(conn *pgx.Conn) error {
		for _, s := range []string{
			`CREATE OR REPLACE FUNCTION inventory.lk_skip_batch_update() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$`,
			`CREATE TRIGGER lk_skip_batch_update BEFORE UPDATE ON inventory.batches FOR EACH ROW EXECUTE FUNCTION inventory.lk_skip_batch_update()`,
		} {
			if _, err := conn.Exec(t.Context(), s); err != nil {
				return err
			}
		}
		return nil
	})
	price := int64(8000)
	r = patch(inventoryports.FillBatchRequest{PurchasePricePaise: &price})
	ownerDo(t, c.f.Pool, func(conn *pgx.Conn) error {
		_, err := conn.Exec(t.Context(), `DROP TRIGGER lk_skip_batch_update ON inventory.batches; DROP FUNCTION inventory.lk_skip_batch_update()`)
		return err
	})
	if r.status != http.StatusConflict || errorCode(t, r.body) != inventoryports.ErrCodeConcurrencyConflict {
		t.Fatalf("a lost race = %d %s, want 409 concurrency_conflict", r.status, r.body)
	}
	if b := get(); b.PurchasePricePaise != nil || b.Version != filled.Version {
		t.Fatalf("after the 409: purchase price %v, version %d; want nothing written", b.PurchasePricePaise, b.Version)
	}
}
