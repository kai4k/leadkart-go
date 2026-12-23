package query_test

import (
	"context"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

type elsewhereFacts struct {
	members map[memberid.ID]query.SignedInElsewhereMember
	holders []memberid.ID
}

func (e elsewhereFacts) GetMember(_ context.Context, _ tenancy.ID, id memberid.ID) (query.SignedInElsewhereMember, error) {
	m, ok := e.members[id]
	if !ok {
		return query.SignedInElsewhereMember{}, membership.ErrNotFound
	}
	return m, nil
}
func (e elsewhereFacts) PersonName(context.Context, person.ID) (string, error) {
	return "Asha Rao", nil
}
func (e elsewhereFacts) ActiveMembershipsHoldingAny(context.Context, tenancy.ID, []string) ([]memberid.ID, error) {
	return e.holders, nil
}

func TestSignedInElsewhereRecipients_NeverTheMember(t *testing.T) {
	t.Parallel()
	const boss = memberid.ID("dddddddd-0000-0000-0000-000000000001")
	f := elsewhereFacts{
		members: map[memberid.ID]query.SignedInElsewhereMember{
			testMembershipID: {ID: testMembershipID, PersonID: testPersonID, Status: membership.StatusActive, ReportsTo: boss},
			boss:             {ID: boss, Status: membership.StatusActive},
		},
		// The member is themself a holder, and so is their manager: each is told at most once, the member never.
		holders: []memberid.ID{testMembershipID, boss, testApproverID},
	}
	got, err := query.NewSignedInElsewhereRecipientsHandler(f).Handle(t.Context(), query.SignedInElsewhereRecipientsQuery{PersonID: testPersonID, In: testTenantID, Member: testMembershipID})
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Asha Rao" || len(got.Tell) != 2 || got.Tell[0] != boss || got.Tell[1] != testApproverID {
		t.Fatalf("got %+v", got)
	}
}

func TestSignedInElsewhereRecipients_TellsNobodyOfALeaverOrAnotherPerson(t *testing.T) {
	t.Parallel()
	f := elsewhereFacts{
		members: map[memberid.ID]query.SignedInElsewhereMember{
			testMembershipID: {ID: testMembershipID, PersonID: testPersonID, Status: membership.StatusLeft},
			testApproverID:   {ID: testApproverID, PersonID: "eeeeeeee-0000-0000-0000-000000000001", Status: membership.StatusActive},
		},
		holders: []memberid.ID{"dddddddd-0000-0000-0000-000000000009"},
	}
	h := query.NewSignedInElsewhereRecipientsHandler(f)
	for _, id := range []memberid.ID{testMembershipID, testApproverID, "ffffffff-0000-0000-0000-000000000001"} {
		got, err := h.Handle(t.Context(), query.SignedInElsewhereRecipientsQuery{PersonID: testPersonID, In: testTenantID, Member: id})
		if err != nil || len(got.Tell) != 0 {
			t.Errorf("%s: got %+v, %v", id, got, err)
		}
	}
}
