package query_test

import (
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"testing"
)

func TestIsCurrentMemberHandler_RefusesZeroQueryWithoutReading(t *testing.T) {
	t.Parallel()
	h := query.NewIsCurrentMemberHandler(untouchedReads{t})
	for _, tc := range []struct {
		name string
		q    query.IsCurrentMemberQuery
	}{
		{"zero query", query.IsCurrentMemberQuery{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := h.Handle(t.Context(), tc.q); err == nil {
				t.Fatal("want a refusal")
			}
		})
	}
}
