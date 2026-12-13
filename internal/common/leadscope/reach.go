package leadscope

import (
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
)

// Reach is whom a caller may act on in a write about members that follows the reporting tree
// and rank (ADR 0069 "acting downward", ADR 0075/0076 own/team/all): the write's counterpart of
// [Scope]. Which reach a caller gets is decided by permissions, never by role names:
//
//   - company: the holder of the write's company-wide permission (the Owner and Administrator
//     tier through tenant.admin) acts on every member they STRICTLY outrank;
//   - any rank: platform staff acting in the company (and super users) act on every member;
//   - team: the holder of the write's team permission acts on the members under them in the
//     reporting tree, at any depth, active or not (a member above or beside them is out);
//   - nobody otherwise.
//
// Never the caller themself (ADR 0069 R4). The zero Reach acts on nobody, so a reach that was
// never resolved can never widen a write. A scope that READS everyone (orders.orders.read_all,
// a functional tier held by dispatch and accounts) widens nothing here.
type Reach struct {
	self    string
	company bool
	anyRank bool
	rank    int
	team    []string // the subtree, the caller excluded
}

// ReachInput is what the caller's port knows: who they are and which tier their permissions
// give them. Rank is the caller's own (ADR 0069: lower is more senior), read when Company.
type ReachInput struct {
	MembershipID string
	Company      bool
	AnyRank      bool
	Rank         int
	Team         bool
}

// TeamRoot is the member whose reporting subtree [ResolveReach] needs, in canonical form: the
// caller, when the input holds the team tier and nothing wider. "" means ResolveReach needs no
// tree, and the caller reads none.
func (in ReachInput) TeamRoot() string {
	if in.AnyRank || in.Company || !in.Team {
		return ""
	}
	self, _ := canonicalUUID(in.MembershipID)
	return self
}

// ResolveReach turns the caller's tier into a Reach. subtree is the reporting tree under
// [ReachInput.TeamRoot], which the caller reads through its own TeamReader port when TeamRoot is
// not ""; it is ignored otherwise.
func ResolveReach(in ReachInput, subtree []hierarchy.Node) Reach {
	self, _ := canonicalUUID(in.MembershipID)
	switch {
	case in.AnyRank:
		return Reach{self: self, company: true, anyRank: true}
	case in.Company:
		return Reach{self: self, company: true, rank: in.Rank}
	case !in.Team || self == "":
		return Reach{}
	}
	r := Reach{self: self}
	for _, n := range subtree {
		if c, ok := canonicalUUID(n.ID); ok && c != self && !slices.Contains(r.team, c) {
			r.team = append(r.team, c)
		}
	}
	return r
}

// Company reports whether the reach is company-wide (members are then not enumerated: the
// caller reads the company's members and asks [Reach.Covers] of each).
func (r Reach) Company() bool { return r.company }

// Any reports whether the reach can cover anyone at all.
func (r Reach) Any() bool { return r.company || len(r.team) > 0 }

// Team returns the members of a team reach (nil for a company-wide one).
func (r Reach) Team() []string { return slices.Clone(r.team) }

// Covers reports whether the caller may act on member, whose rank is memberRank. Never the
// caller; for a team reach, a member of the subtree; for a company-wide one, a member the caller
// strictly outranks (platform staff: any member).
func (r Reach) Covers(member string, memberRank int) bool {
	m, ok := canonicalUUID(member)
	if !ok || m == r.self {
		return false
	}
	switch {
	case r.anyRank:
		return true
	case r.company:
		return r.rank < memberRank
	default:
		return slices.Contains(r.team, m)
	}
}
