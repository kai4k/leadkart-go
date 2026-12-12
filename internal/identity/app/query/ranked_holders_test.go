package query_test

import (
	"context"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

type fixedHolders []query.RankedHolder

func (f fixedHolders) ActiveHoldersWithRank(context.Context, tenant.ID, []string) ([]query.RankedHolder, error) {
	return f, nil
}

func TestRankedHolders_AsTheReadModelAnswers(t *testing.T) {
	t.Parallel()
	want := []query.RankedHolder{{ID: testApproverID, Rank: 10}, {ID: testMembershipID, Rank: 50}}
	h := query.NewRankedHoldersHandler(fixedHolders(want))
	got, err := h.Handle(t.Context(), query.RankedHoldersQuery{TenantID: testTenantID, Permissions: []string{"x"}})
	if err != nil || len(got) != 2 || got[0] != want[0] {
		t.Fatalf("got %v, %v", got, err)
	}
	if _, err := h.Handle(t.Context(), query.RankedHoldersQuery{}); err == nil {
		t.Fatal("want an error for a zero query")
	}
}
