package query_test

import (
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"testing"
)

func TestActiveHoldersOfHandler_RefusesNoPermissionsWithoutReading(t *testing.T) {
	t.Parallel()
	h := query.NewActiveHoldersOfHandler(untouchedReads{t})
	for _, tc := range []struct {
		name string
		q    query.ActiveHoldersOfQuery
	}{
		{"no permissions", query.ActiveHoldersOfQuery{TenantID: testTenantID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := h.Handle(t.Context(), tc.q); err == nil {
				t.Fatal("want a refusal")
			}
		})
	}
}
