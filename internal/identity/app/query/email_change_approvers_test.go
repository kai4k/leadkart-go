package query_test

import (
	"context"
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

type approverFacts struct {
	platform tenant.ID
	holders  []query.RankedHolder
	supers   []membership.ID
}

func (a approverFacts) PlatformTenantID(context.Context) (tenant.ID, error) { return a.platform, nil }
func (a approverFacts) ActiveHoldersWithRank(context.Context, tenant.ID, []string) ([]query.RankedHolder, error) {
	return a.holders, nil
}
func (a approverFacts) ActiveSuperUsers(context.Context, tenant.ID) ([]membership.ID, error) {
	return a.supers, nil
}

func TestEmailChangeApprovers_PlatformOnlySuperUsers(t *testing.T) {
	t.Parallel()
	const staffAdmin, staffSuper = membership.ID("aaaaaaaa-0000-0000-0000-000000000001"), membership.ID("aaaaaaaa-0000-0000-0000-000000000002")
	f := approverFacts{
		platform: testTenantID,
		holders:  []query.RankedHolder{{ID: staffAdmin, Rank: 10}, {ID: staffSuper, Rank: 0}},
		supers:   []membership.ID{staffSuper},
	}
	got, err := query.NewEmailChangeApproversHandler(f).Handle(t.Context(), query.EmailChangeApproversQuery{
		TenantID: testTenantID, Requester: testMembershipID, RequesterRank: 50,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Approvers, []membership.ID{staffSuper}) {
		t.Fatalf("in the platform tenant only a super user decides: got %v", got.Approvers)
	}
}

func TestEmailChangeApprovers_ACompanysAdministratorsAboveTheRequester(t *testing.T) {
	t.Parallel()
	f := approverFacts{holders: []query.RankedHolder{{ID: testApproverID, Rank: 10}, {ID: testPersonMember, Rank: 50}}}
	got, err := query.NewEmailChangeApproversHandler(f).Handle(t.Context(), query.EmailChangeApproversQuery{
		TenantID: testTenantID, Requester: "bbbbbbbb-0000-0000-0000-000000000001", RequesterRank: 50,
	})
	if err != nil || !slices.Equal(got.Approvers, []membership.ID{testApproverID}) || got.TenantID != testTenantID {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestEmailChangeApprovers_StaffRequestGoesToThePlatform(t *testing.T) {
	t.Parallel()
	const platform = tenant.ID("cccccccc-0000-0000-0000-000000000001")
	f := approverFacts{platform: platform, holders: []query.RankedHolder{{ID: testApproverID, Rank: 10}}}
	h := query.NewEmailChangeApproversHandler(f)
	got, err := h.Handle(t.Context(), query.EmailChangeApproversQuery{TenantID: testTenantID, Requester: testMembershipID, Staff: true})
	if err != nil || got.TenantID != platform || !slices.Equal(got.Approvers, []membership.ID{testApproverID}) {
		t.Fatalf("got %+v, %v", got, err)
	}
	f.platform = ""
	if _, err := query.NewEmailChangeApproversHandler(f).Handle(t.Context(), query.EmailChangeApproversQuery{TenantID: testTenantID, Requester: testMembershipID, Staff: true}); err == nil {
		t.Fatal("a staff request with no platform tenant is an error")
	}
}
