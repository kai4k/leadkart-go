package bridges

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
)

// PersonMemberships reads a person's memberships in every company, and one member of a company
// (Identity).
type PersonMemberships interface {
	ListAllForPerson(ctx context.Context, personID person.ID) ([]*membership.Membership, error)
	GetByID(ctx context.Context, tenantID tenant.ID, id membership.ID) (*membership.Membership, error)
}

// PersonReader reads one person (Identity).
type PersonReader interface {
	GetByID(ctx context.Context, id person.ID) (*person.Person, error)
}

// PermissionHolders lists the Active members of a company who hold any of the permissions (Identity).
type PermissionHolders interface {
	ActiveMembershipsHoldingAny(ctx context.Context, tenantID tenant.ID, permissions []string) ([]membership.ID, error)
}

// SignedInElsewhere binds the Notifications port of a sign-in elsewhere (owner decision 4,
// 2026-12-08) to Identity reads: the person's memberships (one read), and for each other company
// where one is current (Active or Inactive, never Left, [membership.Status.IsCurrent]) its members
// who may switch off or mark a member as left ([deactivators]) and the person's
// manager there when Active; never the person themself. A person current nowhere else costs that
// one read.
type SignedInElsewhere struct {
	Memberships PersonMemberships
	Persons     PersonReader
	Holders     PermissionHolders
}

var _ notificationscommand.SignedInElsewhereResolver = SignedInElsewhere{}

// SignedInElsewhere satisfies [notificationscommand.SignedInElsewhereResolver].
func (b SignedInElsewhere) SignedInElsewhere(ctx context.Context, personID uuid.UUID, in tenant.ID) (notificationscommand.SignedInElsewhere, error) {
	pid := person.ID(personID.String())
	all, err := b.Memberships.ListAllForPerson(ctx, pid)
	if err != nil {
		return notificationscommand.SignedInElsewhere{}, fmt.Errorf("signed in elsewhere: memberships: %w", err)
	}
	out := notificationscommand.SignedInElsewhere{}
	for _, m := range all {
		if m.TenantID() == in || !m.Status().IsCurrent() {
			continue
		}
		tell, err := b.tell(ctx, m)
		if err != nil {
			return notificationscommand.SignedInElsewhere{}, err
		}
		out.Companies = append(out.Companies, notificationscommand.ElsewhereCompany{TenantID: m.TenantID(), MembershipID: m.ID(), Tell: tell})
	}
	if len(out.Companies) == 0 {
		return out, nil
	}
	p, err := b.Persons.GetByID(ctx, pid)
	if err != nil {
		return notificationscommand.SignedInElsewhere{}, fmt.Errorf("signed in elsewhere: person: %w", err)
	}
	out.Name = p.DisplayName()
	return out, nil
}

// deactivators are the permissions of a member who may switch off or mark a member as left:
// identity.users.deactivate, or tenant.admin, which implies every permission
// (permission.implication; the Company Owner holds only it).
func deactivators() []string {
	p := permission.IdentityPermissions
	return []string{p.Users.Deactivate, p.Meta.TenantAdmin}
}

// tell is who in m's company is told: its deactivate holders and m's Active manager, once each,
// never m.
func (b SignedInElsewhere) tell(ctx context.Context, m *membership.Membership) ([]membership.ID, error) {
	holders, err := b.Holders.ActiveMembershipsHoldingAny(ctx, m.TenantID(), deactivators())
	if err != nil {
		return nil, fmt.Errorf("signed in elsewhere: holders: %w", err)
	}
	out := make([]membership.ID, 0, len(holders)+1)
	add := func(id membership.ID) {
		if id != m.ID() && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	for _, h := range holders {
		add(h)
	}
	if m.ReportsTo() == "" {
		return out, nil
	}
	boss, err := b.Memberships.GetByID(ctx, m.TenantID(), m.ReportsTo())
	switch {
	case errors.Is(err, membership.ErrNotFound):
		return out, nil
	case err != nil:
		return nil, fmt.Errorf("signed in elsewhere: manager: %w", err)
	}
	if boss.Status() == membership.StatusActive {
		add(boss.ID())
	}
	return out, nil
}
