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

// PersonMemberships reads one member of a company (Identity).
type PersonMemberships interface {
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

// SignedInElsewhere binds the Notifications port of a sign-in on another device to Identity reads
// (one device per login, ADR 0079 amendment fix round 1, I1): only the company of the login that
// signed in is told, through its members who may switch off or mark a member as left
// ([deactivators]) and the member's manager there when Active; never the member themself, and no
// other company. A member no longer current there (Left, or gone) tells nobody.
type SignedInElsewhere struct {
	Memberships PersonMemberships
	Persons     PersonReader
	Holders     PermissionHolders
}

var _ notificationscommand.SignedInElsewhereResolver = SignedInElsewhere{}

// SignedInElsewhere satisfies [notificationscommand.SignedInElsewhereResolver].
func (b SignedInElsewhere) SignedInElsewhere(ctx context.Context, personID uuid.UUID, in tenant.ID, member membership.ID) (notificationscommand.SignedInElsewhere, error) {
	m, err := b.Memberships.GetByID(ctx, in, member)
	switch {
	case errors.Is(err, membership.ErrNotFound):
		return notificationscommand.SignedInElsewhere{}, nil
	case err != nil:
		return notificationscommand.SignedInElsewhere{}, fmt.Errorf("signed in elsewhere: membership: %w", err)
	}
	pid := person.ID(personID.String())
	if m.PersonID() != pid || !m.Status().IsCurrent() {
		return notificationscommand.SignedInElsewhere{}, nil
	}
	tell, err := b.tell(ctx, m)
	if err != nil || len(tell) == 0 {
		return notificationscommand.SignedInElsewhere{}, err
	}
	p, err := b.Persons.GetByID(ctx, pid)
	if err != nil {
		return notificationscommand.SignedInElsewhere{}, fmt.Errorf("signed in elsewhere: person: %w", err)
	}
	return notificationscommand.SignedInElsewhere{Name: p.DisplayName(), Tell: tell}, nil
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
