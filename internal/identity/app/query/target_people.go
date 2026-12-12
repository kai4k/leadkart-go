package query

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// MemberWithRoles is a member of a company with the roles assigned to them (live or not: the rank
// rule skips an inactive one).
type MemberWithRoles struct {
	ID        membership.ID
	PersonID  person.ID
	FirstName string
	LastName  string
	Status    string
	ReportsTo membership.ID
	Roles     []*role.Role
}

// MemberRolesReader is the read model of members with their roles; all asks for every member of
// the company, else only ids. Ordered by id.
type MemberRolesReader interface {
	ListMembersWithRoles(ctx context.Context, tenantID tenant.ID, ids []membership.ID, all bool) ([]MemberWithRoles, error)
}

// TargetPeopleQuery asks for the members the sales targets are set for: every member of the
// company (All) or only IDs.
type TargetPeopleQuery struct {
	TenantID tenant.ID
	IDs      []membership.ID
	All      bool
}

// TargetPerson is a member as the targets grid needs them.
type TargetPerson struct {
	MembershipID membership.ID
	PersonID     person.ID
	Name         string
	Active       bool
	ReportsTo    membership.ID
	// Rank is the member's authority rank: [authority.RankOf] over their roles (99 with none).
	Rank int
}

// TargetPeopleHandler serves Orders the members of the tree with their rank. The rank is the ADR
// 0069 rule ([authority.RankOf]: the lowest level among the live roles, 99 with none, a level-0 role
// that is not the Company Owner system role counting at the user tier), applied in Go to the roles
// read, never restated as SQL.
type TargetPeopleHandler struct{ members MemberRolesReader }

// NewTargetPeopleHandler wires the handler.
func NewTargetPeopleHandler(m MemberRolesReader) TargetPeopleHandler {
	if m == nil {
		panic("query: NewTargetPeopleHandler members required")
	}
	return TargetPeopleHandler{members: m}
}

// Handle answers the members, ordered by id.
func (h TargetPeopleHandler) Handle(ctx context.Context, q TargetPeopleQuery) ([]TargetPerson, error) {
	if q.TenantID.IsZero() {
		return nil, errors.New("target_people: tenant id required")
	}
	members, err := h.members.ListMembersWithRoles(ctx, q.TenantID, q.IDs, q.All)
	if err != nil {
		return nil, fmt.Errorf("target_people: %w", err)
	}
	out := make([]TargetPerson, 0, len(members))
	for _, m := range members {
		out = append(out, TargetPerson{
			MembershipID: m.ID, PersonID: m.PersonID, Name: strings.TrimSpace(m.FirstName + " " + m.LastName),
			Active: m.Status == membership.StatusActive.String(), ReportsTo: m.ReportsTo,
			Rank: authority.RankOf(m.Roles).Int(),
		})
	}
	return out, nil
}
