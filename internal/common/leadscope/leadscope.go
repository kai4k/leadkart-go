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
//	leadscope.Resolve(ctx, team, tenantID, Input{MembershipID, All, Team, Unassigned}) (Scope, error)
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
//	LeadFilter / CanSeeLead  list filter and single-lead check over a [LeadSource]
//
// The zero Scope sees nothing, so a scope that was never resolved cannot leak. A
// module that cannot resolve a scope (a database error) answers 500, never an
// empty scope (ADR 0076 section 2.8).
//
// The tree comes from [hierarchy.Reader] and includes members who have left (H4): a
// leaver's records stay visible to the chain above them. Left members are in
// Members() and Allows(), and never in MayAssignTo(); an inactive member (ADR 0079)
// has not left and stays assignable.
//
// The package knows no module: the hierarchy and the lead assignments arrive
// through the two small interfaces below, bound in the composition root.
package leadscope

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// TeamReader answers who is under a member in the reporting tree. It is the one
// method of [hierarchy.Reader] a scope needs.
type TeamReader interface {
	// Subtree returns the member and everyone under them, any depth, left or not.
	Subtree(ctx context.Context, tenantID tenancy.ID, membershipID string) ([]hierarchy.Node, error)
}

// LeadSource answers which leads are assigned to whom. It is read-only and
// tenant-scoped; the implementation lives in the composition root, because the
// assignment is owned by CRM and another module may not read its schema.
type LeadSource interface {
	// LeadIDsAssignedTo returns the ids of the tenant's leads whose current
	// assignee is one of members.
	LeadIDsAssignedTo(ctx context.Context, tenantID tenancy.ID, members []string) ([]string, error)
	// AssigneeOf returns a lead's current assignee ("" when it is unassigned) and whether the
	// lead exists in the tenant at all: an unknown lead is not an unassigned one.
	AssigneeOf(ctx context.Context, tenantID tenancy.ID, leadID string) (assignee string, found bool, err error)
}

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

// Resolve turns the caller's permissions into a Scope. A nil team is fine for a
// module without a team tier (in.Team false); in.Team with no reader is a wiring
// error, never a silent downgrade to own.
func Resolve(ctx context.Context, team TeamReader, tenantID tenancy.ID, in Input) (Scope, error) {
	if in.All {
		return All(), nil
	}
	self, ok := canonicalUUID(in.MembershipID)
	if !ok {
		return Scope{unassigned: in.Unassigned}, nil // no usable identity: no records of their own
	}
	if !in.Team {
		return Scope{unassigned: in.Unassigned, members: []string{self}, assignable: []string{self}}, nil
	}
	if team == nil {
		return Scope{}, errors.New("leadscope: team scope needs a TeamReader")
	}
	nodes, err := team.Subtree(ctx, tenantID, self)
	if err != nil {
		return Scope{}, fmt.Errorf("leadscope: list team: %w", err)
	}
	s := Scope{unassigned: in.Unassigned, members: []string{self}, assignable: []string{self}}
	for _, n := range nodes {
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
	return s, nil
}

// LeadFilter turns the scope into a list filter: restricted false means no
// filter; otherwise the list is limited to the returned lead ids (possibly none).
// The ids are the leads ASSIGNED to the scope's members; a scope that also sees
// the unassigned pool exposes that through [Scope.SeesUnassigned] and the module
// that has such leads (CRM) adds them itself.
func (s Scope) LeadFilter(ctx context.Context, src LeadSource, tenantID tenancy.ID) (ids []string, restricted bool, err error) {
	if s.all {
		return nil, false, nil
	}
	if len(s.members) == 0 {
		return nil, true, nil
	}
	ids, err = src.LeadIDsAssignedTo(ctx, tenantID, s.members)
	if err != nil {
		return nil, true, fmt.Errorf("leadscope: lead ids: %w", err)
	}
	return ids, true, nil
}

// CanSeeLead reports whether one lead is visible to the scope.
func (s Scope) CanSeeLead(ctx context.Context, src LeadSource, tenantID tenancy.ID, leadID string) (bool, error) {
	if s.all {
		return true, nil
	}
	if len(s.members) == 0 && !s.unassigned {
		return false, nil
	}
	_, visible, err := s.LeadAccess(ctx, src, tenantID, leadID)
	return visible, err
}

// LeadAccess looks one lead up and answers whether it exists in the tenant and whether the scope
// sees it, for the whole-company scope too (CanSeeLead answers true there without a lookup).
// Quotation create uses it so an unknown lead id is 404 for every caller.
func (s Scope) LeadAccess(ctx context.Context, src LeadSource, tenantID tenancy.ID, leadID string) (found, visible bool, err error) {
	assignee, found, err := src.AssigneeOf(ctx, tenantID, leadID)
	if err != nil {
		return false, false, fmt.Errorf("leadscope: lead assignee: %w", err)
	}
	// An unknown lead is never visible: it is not "unassigned" (review G4 M-5).
	return found, found && s.Allows(assignee), nil
}

func canonical(id string) string { return strings.ToLower(strings.TrimSpace(id)) }

func canonicalUUID(id string) (string, bool) {
	u, err := uuid.Parse(strings.TrimSpace(id))
	if err != nil {
		return "", false
	}
	return u.String(), true
}
