// Package leadscope is THE rule for which lead-linked records a caller sees
// (ADR 0075): own = records on leads assigned to me; team = mine plus everyone
// under me in the reporting hierarchy; all = the whole company. Which of the
// three a caller gets is decided by permissions on their roles, never by role
// names: the caller's port passes two booleans (holds the module's read_all,
// holds its read_team) and Resolve turns them into a [Scope].
//
// CRM resolves its lead reads through it (own or all today) and Orders resolves
// orders and quotations through it; any later lead-linked module does the same.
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

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// TeamReader answers who reports to a member.
type TeamReader interface {
	// ListSubordinateMembershipIDs returns the member and everyone under them in
	// the reporting hierarchy (transitively), as canonical ids.
	ListSubordinateMembershipIDs(ctx context.Context, tenantID tenancy.ID, membershipID string) ([]string, error)
}

// LeadSource answers which leads are assigned to whom. It is read-only and
// tenant-scoped; the implementation lives in the composition root, because the
// assignment is owned by CRM and another module may not read its schema.
type LeadSource interface {
	// LeadIDsAssignedTo returns the ids of the tenant's leads whose current
	// assignee is one of members.
	LeadIDsAssignedTo(ctx context.Context, tenantID tenancy.ID, members []string) ([]string, error)
	// AssigneeOf returns a lead's current assignee, "" when it is unassigned or
	// does not exist in the tenant.
	AssigneeOf(ctx context.Context, tenantID tenancy.ID, leadID string) (string, error)
}

// Input is what the caller's port knows: who they are and which tiers their
// permissions give them. Team is meaningful only for a module that has a team tier.
type Input struct {
	MembershipID string
	All          bool // holds the module's read_all (or operator reach)
	Team         bool // holds the module's read_team
}

// Scope is the resolved visibility. The zero Scope sees nothing, so a scope that
// was never resolved can never leak.
type Scope struct {
	all     bool
	members []string
}

// All is the unrestricted scope.
func All() Scope { return Scope{all: true} }

// Unrestricted reports whether the scope is the whole company.
func (s Scope) Unrestricted() bool { return s.all }

// Members returns the assignees whose leads are visible (nil when unrestricted).
func (s Scope) Members() []string { return slices.Clone(s.members) }

// Allows reports whether a lead assigned to assignee is visible. An unassigned
// lead ("") is visible only to an unrestricted scope.
func (s Scope) Allows(assignee string) bool {
	if s.all {
		return true
	}
	return assignee != "" && slices.Contains(s.members, canonical(assignee))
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
		return Scope{}, nil // no usable identity: nothing
	}
	if !in.Team {
		return Scope{members: []string{self}}, nil
	}
	if team == nil {
		return Scope{}, errors.New("leadscope: team scope needs a TeamReader")
	}
	under, err := team.ListSubordinateMembershipIDs(ctx, tenantID, self)
	if err != nil {
		return Scope{}, fmt.Errorf("leadscope: list team: %w", err)
	}
	members := []string{self}
	for _, m := range under {
		if c, ok := canonicalUUID(m); ok && !slices.Contains(members, c) {
			members = append(members, c)
		}
	}
	return Scope{members: members}, nil
}

// LeadFilter turns the scope into a list filter: restricted false means no
// filter; otherwise the list is limited to the returned lead ids (possibly none).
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
	if len(s.members) == 0 {
		return false, nil
	}
	assignee, err := src.AssigneeOf(ctx, tenantID, leadID)
	if err != nil {
		return false, fmt.Errorf("leadscope: lead assignee: %w", err)
	}
	return s.Allows(assignee), nil
}

func canonical(id string) string { return strings.ToLower(strings.TrimSpace(id)) }

func canonicalUUID(id string) (string, bool) {
	u, err := uuid.Parse(strings.TrimSpace(id))
	if err != nil {
		return "", false
	}
	return u.String(), true
}
