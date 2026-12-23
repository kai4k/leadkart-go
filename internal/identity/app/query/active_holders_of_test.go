package query_test

import (
	"context"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
)

type fixedActiveHolders []memberid.ID

func (f fixedActiveHolders) ActiveMembershipsHoldingAny(context.Context, tenancy.ID, []string) ([]memberid.ID, error) {
	return f, nil
}

func TestActiveHoldersOf_AsTheReadModelAnswers(t *testing.T) {
	t.Parallel()
	h := query.NewActiveHoldersOfHandler(fixedActiveHolders{testApproverID})
	got, err := h.Handle(t.Context(), query.ActiveHoldersOfQuery{TenantID: testTenantID, Permissions: []string{"x"}})
	if err != nil || len(got) != 1 || got[0] != testApproverID.String() {
		t.Fatalf("got %v, %v", got, err)
	}
	if _, err := h.Handle(t.Context(), query.ActiveHoldersOfQuery{TenantID: testTenantID}); err == nil {
		t.Fatal("want an error with no permissions asked")
	}
}
