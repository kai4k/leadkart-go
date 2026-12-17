// Package leadscope is THE rule for which lead-linked records a caller sees
// (ADR 0075, 0076): own = records on leads assigned to me; team = mine plus
// everyone under me in the reporting tree; all = the whole company. Which of the
// three a caller gets is decided by permissions on their roles, never by role
// names: the caller's port passes which scope permissions the caller holds and
// [Resolve] turns them into a [Scope].
//
// # The resolver API (stable; Phase B modules consume exactly this)
//
//	authn.ResolveLeadScope(ctx, team, leadscope.Perms{ReadAll, ReadTeam, ReadUnassigned}) (Scope, error)
//	leadscope.Resolve(Input{MembershipID, All, Team, Unassigned}, subtree) Scope
//
// A module calls authn.ResolveLeadScope once per request with ITS OWN permission
// names (an empty ReadTeam or ReadUnassigned means the module has no such tier),
// and reuses the result for every check in that request. The see-everything set
// (Company Owner and the Administrator tier through tenant.admin, Super Admin and
// platform users holding platform.tenants.view) is all-scope without any module
// naming it. Functional all (dispatch and accounts on orders) is just a role that
// holds the module's read_all.
//
// The Scope then answers:
//
//	Unrestricted()           the whole company (no filter)
//	Members()                the assignees whose records are visible (nil when unrestricted)
//	Allows(assignee)         is a record owned by assignee visible; "" is an unassigned lead
//	SeesUnassigned()         may the caller see leads with no assignee (CRM, V5)
//	MayAssignTo(member)      is member an eligible assignment target for this caller (W5)
//	LeadFilter()             the assignees a list is limited to (restricted false: no filter)
//	Narrow(requested, unassigned) a list's owner filter intersected with the scope (ADR 00NN)
//	LeadVerdict / SeesLead   a single-lead check, decided by the scope alone or from the lead's assignee
//
// The zero Scope sees nothing, so a scope that was never resolved cannot leak. A
// module that cannot resolve a scope (a database error) answers 500, never an
// empty scope (ADR 0076 section 2.8).
//
// The tree includes members who have left (H4): a leaver's records stay visible to the chain
// above them. Left members are in Members() and Allows(), and never in MayAssignTo(); an
// inactive member (ADR 0079) has not left and stays assignable.
//
// The package is pure and knows no module: it does no I/O. The caller reads the subtree under
// [Input.TeamRoot] through its own TeamReader port, and the lead assignments through its own
// LeadSource port, both bound in the composition root (design 2026-12-12 §4.9).
package leadscope

import (
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
)

// Perms names the permissions of one module that widen what its read shows. A
// module fills only the tiers it has: an empty name means "no such tier".
type Perms struct {
	ReadAll        string // the whole company
	ReadTeam       string // own plus everyone under the caller
	ReadUnassigned string // leads with no assignee yet (CRM, V5)
}

// Input is what the caller's port knows: who they are and which tiers their
// permissions give them. Team is meaningful only for a module that has a team tier.
type Input struct {
	MembershipID string
	All          bool // holds the module's read_all (or operator reach)
	Team         bool // holds the module's read_team
	Unassigned   bool // holds the module's read_unassigned
}

// Scope is the resolved visibility. The zero Scope sees nothing, so a scope that
// was never resolved can never leak.
type Scope struct {
	all        bool
	unassigned bool
	members    []string // everyone in scope, inactive included (H4)
	assignable []string // everyone in scope who has not left: eligible assignment targets (W5, ADR 0079)
}

// All is the unrestricted scope.
func All() Scope { return Scope{all: true, unassigned: true} }

// Unrestricted reports whether the scope is the whole company.
func (s Scope) Unrestricted() bool { return s.all }

// SeesUnassigned reports whether the scope includes leads that have no assignee
// (ADR 0076 V5): true for the whole company and for holders of the module's
// read_unassigned.
func (s Scope) SeesUnassigned() bool { return s.all || s.unassigned }

// Members returns the assignees whose records are visible (nil when unrestricted).
func (s Scope) Members() []string { return slices.Clone(s.members) }

// MemberCount is how many assignees the scope holds, without the copy [Scope.Members] makes.
func (s Scope) MemberCount() int { return len(s.members) }

// Allows reports whether a record owned by assignee is visible. An unassigned
// lead ("") is visible only to a scope that [Scope.SeesUnassigned].
func (s Scope) Allows(assignee string) bool {
	if s.all {
		return true
	}
	if strings.TrimSpace(assignee) == "" {
		return s.unassigned
	}
	return slices.Contains(s.members, canonical(assignee))
}

// MayAssignTo reports whether member is an eligible assignment target for the
// caller (ADR 0076 W5): for a restricted scope, a member of the caller's
// team who has not left (an inactive one stays assignable, ADR 0079); for the
// unrestricted scope true, and the caller must still confirm that member has not
// left the company (the scope does not enumerate it).
// The zero scope assigns to nobody.
func (s Scope) MayAssignTo(member string) bool {
	if s.all {
		return true
	}
	return slices.Contains(s.assignable, canonical(member))
}

// TeamRoot is the member whose reporting subtree [Resolve] needs, in canonical form: the caller,
// when the input holds the team tier and nothing wider. "" means Resolve needs no tree, and the
// caller reads none.
func (in Input) TeamRoot() string {
	if in.All || !in.Team {
		return ""
	}
	self, _ := canonicalUUID(in.MembershipID)
	return self
}

// Resolve turns the caller's permissions into a Scope. subtree is the reporting tree under
// [Input.TeamRoot] (leavers included, H4), which the caller reads through its own TeamReader port
// when TeamRoot is not ""; it is ignored otherwise.
func Resolve(in Input, subtree []hierarchy.Node) Scope {
	if in.All {
		return All()
	}
	self, ok := canonicalUUID(in.MembershipID)
	if !ok {
		return Scope{unassigned: in.Unassigned} // no usable identity: no records of their own
	}
	s := Scope{unassigned: in.Unassigned, members: []string{self}, assignable: []string{self}}
	if !in.Team {
		return s
	}
	for _, n := range subtree {
		c, ok := canonicalUUID(n.ID)
		if !ok {
			continue
		}
		if !slices.Contains(s.members, c) {
			s.members = append(s.members, c)
		}
		if !n.Left && !slices.Contains(s.assignable, c) {
			s.assignable = append(s.assignable, c)
		}
	}
	return s
}

// LeadFilter turns the scope into a list filter: restricted false means no filter; otherwise the
// list is limited to the leads ASSIGNED to members, which the caller reads through its own
// LeadSource port (none at all when members is empty). A scope that also sees the unassigned pool
// exposes that through [Scope.SeesUnassigned] and the module that has such leads (CRM) adds them
// itself.
func (s Scope) LeadFilter() (members []string, restricted bool) {
	if s.all {
		return nil, false
	}
	return slices.Clone(s.members), true
}

// Narrow intersects a list's owner filter with the scope (ADR 00NN, list sort and filter). requested is
// the union the caller built: the `owner` values and the `team` member's subtree it read through its
// TeamReader (leavers included, H4); unassigned is `owner=none`.
//
// Nothing requested (no owner and not the pool) is the scope's own [Scope.LeadFilter], with no pool:
// the list reads as it does unfiltered. Otherwise members are the requested ids the scope allows,
// canonical, each once, in the order given (a blank or malformed id is nobody); pool is true only
// when the pool was asked for and the scope [Scope.SeesUnassigned]; and restricted is true even for
// the whole company, because a filter is a restriction. No members and no pool is an empty page,
// never the whole company: `owner=none` from a caller who cannot see the pool, or an owner outside
// the scope, reads nothing (member ids are not records: no 403, no 404).
func (s Scope) Narrow(requested []string, unassigned bool) (members []string, pool, restricted bool) {
	if len(requested) == 0 && !unassigned {
		members, restricted = s.LeadFilter()
		return members, false, restricted
	}
	members = []string{}
	for _, id := range requested {
		c, ok := canonicalUUID(id)
		if !ok || slices.Contains(members, c) || !s.Allows(c) {
			continue
		}
		members = append(members, c)
	}
	return members, unassigned && s.SeesUnassigned(), true
}

// LeadVerdict answers a single-lead check where the scope alone decides it: the whole company sees
// every lead, a scope with nobody in it and no unassigned pool sees none. known false means the
// caller reads the lead's assignee through its own LeadSource port and asks [Scope.SeesLead].
func (s Scope) LeadVerdict() (visible, known bool) {
	switch {
	case s.all:
		return true, true
	case len(s.members) == 0 && !s.unassigned:
		return false, true
	}
	return false, false
}

// SeesLead answers whether one looked-up lead is visible: found says the lead exists in the tenant
// (an unknown lead is never visible: it is not "unassigned", review G4 M-5), assignee is its
// current assignee ("" when unassigned).
func (s Scope) SeesLead(assignee string, found bool) bool { return found && s.Allows(assignee) }

func canonical(id string) string { return strings.ToLower(strings.TrimSpace(id)) }

func canonicalUUID(id string) (string, bool) {
	u, err := uuid.Parse(strings.TrimSpace(id))
	if err != nil {
		return "", false
	}
	return u.String(), true
}
