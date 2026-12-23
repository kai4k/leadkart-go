package query_test

import (
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"testing"
)

func TestRankedHoldersHandler_RefusesIncompleteQueryWithoutReading(t *testing.T) {
	t.Parallel()
	h := query.NewRankedHoldersHandler(untouchedReads{t})
	for _, tc := range []struct {
		name string
		q    query.RankedHoldersQuery
	}{
		{"zero query", query.RankedHoldersQuery{}},
		{"no permissions", query.RankedHoldersQuery{TenantID: testTenantID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := h.Handle(t.Context(), tc.q); err == nil {
				t.Fatal("want a refusal")
			}
		})
	}
}
