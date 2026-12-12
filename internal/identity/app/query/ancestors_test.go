package query_test

import (
	"context"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
)

type fixedAncestors []hierarchy.Node

func (f fixedAncestors) Ancestors(context.Context, tenancy.ID, string) ([]hierarchy.Node, error) {
	return f, nil
}

func TestAncestors_NearestFirstAsTheTreeAnswers(t *testing.T) {
	t.Parallel()
	want := []hierarchy.Node{{ID: testApproverID.String(), Depth: 1}, {ID: testMembershipID.String(), Depth: 2, Left: true}}
	got, err := query.NewAncestorsHandler(fixedAncestors(want)).Handle(t.Context(), query.AncestorsQuery{TenantID: testTenantID, MemberID: testPersonMember})
	if err != nil || len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("got %v, %v", got, err)
	}
	if _, err := query.NewAncestorsHandler(fixedAncestors(nil)).Handle(t.Context(), query.AncestorsQuery{}); err == nil {
		t.Fatal("want an error for a zero query")
	}
}

const testPersonMember = testMembershipID
