package emailchange

import (
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
)

// Holder is an Active member who holds the permission a decision needs, with their rank
// ([authority.RankOf]).
type Holder struct {
	ID   memberid.ID
	Rank int
}

// CompanyApprovers are who decides a company email-change request (ADR 0078, review ACR-I4): of the
// holders of the sign-in permission, those the credential rule lets decide
// ([authority.Actor.MayManageCredentials]: the Administrator tier, strictly above the requester),
// never the requester. In the platform tenant only a super user decides, so only its super users
// are kept (inPlatform).
func CompanyApprovers(holders []Holder, requester memberid.ID, requesterRank int, inPlatform bool, supers []memberid.ID) []memberid.ID {
	out := []memberid.ID{}
	for _, h := range holders {
		if h.ID != requester && h.Rank <= authority.RankAdmin.Int() && h.Rank < requesterRank {
			out = append(out, h.ID)
		}
	}
	if inPlatform {
		return onlySuperUsers(out, requester, supers)
	}
	return out
}

// StaffApprovers are who decides a request LeadKart staff decide: the platform tenant's holders of
// platform.users.manage. A staff member's own request (ownRequest) is decided by a super user other
// than the requester only.
func StaffApprovers(holders []Holder, requester memberid.ID, ownRequest bool, supers []memberid.ID) []memberid.ID {
	out := make([]memberid.ID, 0, len(holders))
	for _, h := range holders {
		out = append(out, h.ID)
	}
	if ownRequest {
		return onlySuperUsers(out, requester, supers)
	}
	return out
}

// onlySuperUsers keeps the candidates who are super users, never the requester.
func onlySuperUsers(candidates []memberid.ID, requester memberid.ID, supers []memberid.ID) []memberid.ID {
	out := []memberid.ID{}
	for _, id := range candidates {
		if id != requester && slices.Contains(supers, id) {
			out = append(out, id)
		}
	}
	return out
}
