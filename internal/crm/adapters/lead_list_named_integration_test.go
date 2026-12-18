//go:build integration

package adapters_test

import (
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// leadListNamed is the named arguments of a lead-list walk statement: every filter off, the company's walk with the whole scan budget and no residual,
// the first page of a newest-first list, then over (what the test cares about) on top. The nullable filters stay unset.
func leadListNamed(tenantID any, over map[string]any) map[string]any {
	out := map[string]any{
		"tenant_id":  tenantID,
		"source_set": false, "want_purchased": false, "want_manual": false, "want_imported": false,
		"no_follow_up": false, "has_phone": false, "has_gst_flag": false, "has_drug_licence_flag": false,
		"owner_restricted": false, "owner_pool": false,
		"missing": "", "page_size": 51,
		"walk": "company", "scan_budget": pagination.ScanBudget, "has_residual": false,
		"cursor_time": pagination.FirstPageTime(true), "cursor_id": uuid.Max,
	}
	for k, v := range over {
		out[k] = v
	}
	return out
}
