//go:build integration

package hosttest

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
)

// catalogClient is the owner of a fresh company, importing.
type CatalogClient struct {
	F     HTTPFixture
	Owner RegisteredTenant
}

// send posts one chunk as token under the command id cmdID.
func (c CatalogClient) Send(t *testing.T, path, token, cmdID string, body any) HttpResp {
	t.Helper()
	return c.F.DoWithHeaders(t, http.MethodPost, path, token, body,
		map[string]string{"X-Command-Id": cmdID, "X-Forwarded-For": "198.51.100.11"})
}

func (c CatalogClient) land(t *testing.T, path string, importID uuid.UUID, dryRun bool, body any) []bulkimport.Landed {
	t.Helper()
	r := c.Send(t, path, c.Owner.AccessToken, uuid.NewString(), body)
	c.F.WantStatus(t, path, r, http.StatusOK)
	out := DecodeInto[LandedAnswer](t, r.Body)
	if out.ImportID != importID {
		t.Fatalf("import_id = %s, want %s", out.ImportID, importID)
	}
	return out.Results
}

func (c CatalogClient) Products(t *testing.T, importID uuid.UUID, rows ...inventorycommand.ImportProductRow) []bulkimport.Landed {
	t.Helper()
	return c.land(t, "/api/v1/inventory/products/bulk", importID, false, bulkimport.LandingRequest[inventorycommand.ImportProductRow]{
		ImportID: importID, FileName: "nemo.xlsx", LastChunk: true, Rows: rows})
}

func (c CatalogClient) Batches(t *testing.T, importID uuid.UUID, rows ...inventorycommand.ImportBatchRow) []bulkimport.Landed {
	t.Helper()
	return c.land(t, "/api/v1/inventory/batches/bulk", importID, false, bulkimport.LandingRequest[inventorycommand.ImportBatchRow]{
		ImportID: importID, FileName: "nemo.xlsx", LastChunk: true, Rows: rows})
}

// onHand is the batch's on-hand stock and its ledger rows, as the API reads them.
func (c CatalogClient) OnHand(t *testing.T, batchID string) (int64, []map[string]any) {
	t.Helper()
	r := c.F.Do(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, c.Owner.AccessToken, nil)
	c.F.WantStatus(t, "GET batch", r, http.StatusOK)
	b := DecodeInto[struct {
		QuantityOnHand int64 `json:"quantity_on_hand"`
	}](t, r.Body)
	r = c.F.Do(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID+"/movements", c.Owner.AccessToken, nil)
	c.F.WantStatus(t, "GET movements", r, http.StatusOK)
	m := DecodeInto[struct {
		Items []map[string]any `json:"items"`
	}](t, r.Body)
	return b.QuantityOnHand, m.Items
}

func WantCatalogStates(t *testing.T, what string, rows []bulkimport.Landed, want ...bulkimport.State) {
	t.Helper()
	got := LandedStates(rows)
	if len(got) != len(want) {
		t.Fatalf("%s: states %v, want %v", what, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s: states %v, want %v (%+v)", what, got, want, rows)
		}
	}
}
