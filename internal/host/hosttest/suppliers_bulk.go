//go:build integration

package hosttest

import (
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

const (
	BulkGSTIN27      = "27AAACM1234C1Z5"
	BulkTakenGSTIN   = "27AAACT1234C1Z5"
	BulkDrugLicence  = "MH-W-20B-54321"
	BulkMfgLicence   = "ML/MH/1"
	SuppliersBulkURL = "/api/v1/purchase/suppliers/bulk"
)

// landedAnswer is a bulk route's 200 answer (every per-row kind).
type LandedAnswer struct {
	ImportID uuid.UUID           `json:"import_id"`
	Results  []bulkimport.Landed `json:"results"`
}

// landedStates is the rows' states, in order (every bulk http: suppliers, catalogue, customers).
func LandedStates(rows []bulkimport.Landed) []bulkimport.State {
	out := make([]bulkimport.State, 0, len(rows))
	for _, l := range rows {
		out = append(out, l.State)
	}
	return out
}
