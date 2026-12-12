package query_test

import (
	"context"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
)

type currentMembers map[string]bool

func (c currentMembers) IsCurrentMember(_ context.Context, _ tenancy.ID, id string) (bool, error) {
	return c[id], nil
}

func TestIsCurrentMember_AsksTheTreeByTheMembersId(t *testing.T) {
	t.Parallel()
	h := query.NewIsCurrentMemberHandler(currentMembers{testMembershipID.String(): true})
	if ok, err := h.Handle(t.Context(), query.IsCurrentMemberQuery{TenantID: testTenantID, MemberID: testMembershipID}); err != nil || !ok {
		t.Fatalf("current member: %v, %v", ok, err)
	}
	if ok, _ := h.Handle(t.Context(), query.IsCurrentMemberQuery{TenantID: testTenantID, MemberID: testApproverID}); ok {
		t.Fatal("a stranger is not current")
	}
	if _, err := h.Handle(t.Context(), query.IsCurrentMemberQuery{}); err == nil {
		t.Fatal("want an error for a zero query")
	}
}
