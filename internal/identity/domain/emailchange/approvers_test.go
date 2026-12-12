package emailchange_test

import (
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

func TestCompanyApprovers_AdministratorsStrictlyAboveTheRequester(t *testing.T) {
	t.Parallel()
	holders := []emailchange.Holder{
		{ID: "owner", Rank: authority.RankOwner.Int()},
		{ID: "admin", Rank: authority.RankAdmin.Int()},
		{ID: "peer", Rank: authority.RankAdmin.Int()},
		{ID: "manager", Rank: authority.RankManager.Int()},
		{ID: "requester", Rank: authority.RankAdmin.Int()},
	}
	got := emailchange.CompanyApprovers(holders, "requester", authority.RankAdmin.Int()+1, false, nil)
	if want := []membership.ID{"owner", "admin", "peer"}; !slices.Equal(got, want) {
		t.Errorf("approvers = %v, want %v (never the requester, never below the Administrator tier)", got, want)
	}
	// An Administrator asking is decided by the Owner only: peers are not strictly above.
	got = emailchange.CompanyApprovers(holders, "admin", authority.RankAdmin.Int(), false, nil)
	if want := []membership.ID{"owner"}; !slices.Equal(got, want) {
		t.Errorf("approvers of an Administrator = %v, want %v", got, want)
	}
}

func TestEmailChangeApprovers_PlatformOnlySuperUsers(t *testing.T) {
	t.Parallel()
	holders := []emailchange.Holder{{ID: "staff", Rank: 0}, {ID: "super", Rank: 0}, {ID: "requester", Rank: 0}}
	supers := []membership.ID{"super", "requester"}

	if got := emailchange.CompanyApprovers(holders, "requester", 50, true, supers); !slices.Equal(got, []membership.ID{"super"}) {
		t.Errorf("company request inside the platform tenant: %v, want only the super user who is not the requester", got)
	}
	if got := emailchange.CompanyApprovers(holders, "requester", 50, true, nil); len(got) != 0 {
		t.Errorf("with no super user nobody decides, got %v", got)
	}
	if got := emailchange.StaffApprovers(holders, "requester", true, supers); !slices.Equal(got, []membership.ID{"super"}) {
		t.Errorf("a staff member's own request: %v, want only a super user other than the requester", got)
	}
	if got := emailchange.StaffApprovers(holders, "requester", false, supers); !slices.Equal(got, []membership.ID{"staff", "super", "requester"}) {
		t.Errorf("a company member's request staff decide: %v, want every holder", got)
	}
}
