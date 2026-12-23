package query_test

import (
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"testing"
)

func TestAncestorsHandler_RefusesZeroQueryWithoutReading(t *testing.T) {
	t.Parallel()
	h := query.NewAncestorsHandler(untouchedReads{t})
	for _, tc := range []struct {
		name string
		q    query.AncestorsQuery
	}{
		{"zero query", query.AncestorsQuery{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := h.Handle(t.Context(), tc.q); err == nil {
				t.Fatal("want a refusal")
			}
		})
	}
}
