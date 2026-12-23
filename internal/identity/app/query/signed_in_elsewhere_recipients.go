package query

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// SignedInElsewhereMember is a member of a company as the sign-in notice needs them.
type SignedInElsewhereMember struct {
	ID        memberid.ID
	PersonID  person.ID
	Status    membership.Status
	ReportsTo memberid.ID
}

// SignedInElsewhereReadModel is what the notice reads: one member of a company
// ([membership.ErrNotFound] when it has none), a person's display name, and the Active holders of
// permissions.
type SignedInElsewhereReadModel interface {
	GetMember(ctx context.Context, tenantID tenancy.ID, id memberid.ID) (SignedInElsewhereMember, error)
	PersonName(ctx context.Context, id person.ID) (string, error)
	ActiveMembershipsHoldingAny(ctx context.Context, tenantID tenancy.ID, permissions []string) ([]memberid.ID, error)
}

// SignedInElsewhereRecipientsQuery asks who is told that the login of Member in In signed in on
// another device.
type SignedInElsewhereRecipientsQuery struct {
	PersonID person.ID
	In       tenancy.ID
	Member   memberid.ID
}

// SignedInElsewhereRecipients is whose sign-in it was and who is told; nobody when the member is no
// longer current there.
type SignedInElsewhereRecipients struct {
	Name string
	Tell []memberid.ID
}

// SignedInElsewhereRecipientsHandler serves Notifications who is told when a login's earlier session
// ends because it signed in on another device (one device per login, ADR 0079 amendment fix round 1,
// I1): only the company of that login, through its members who may switch off or mark a member as
// left and the member's manager there when Active; never the member themself, and no other company.
// A member no longer current there (Left, or gone), or whose person is not the one named, tells nobody.
type SignedInElsewhereRecipientsHandler struct{ facts SignedInElsewhereReadModel }

// NewSignedInElsewhereRecipientsHandler wires the handler.
func NewSignedInElsewhereRecipientsHandler(f SignedInElsewhereReadModel) SignedInElsewhereRecipientsHandler {
	if f == nil {
		panic("query: NewSignedInElsewhereRecipientsHandler facts required")
	}
	return SignedInElsewhereRecipientsHandler{facts: f}
}

// Handle answers who is told.
func (h SignedInElsewhereRecipientsHandler) Handle(ctx context.Context, q SignedInElsewhereRecipientsQuery) (SignedInElsewhereRecipients, error) {
	if q.PersonID.IsZero() || q.In.IsZero() || q.Member.IsZero() {
		return SignedInElsewhereRecipients{}, errors.New("signed_in_elsewhere_recipients: person, company and member required")
	}
	m, err := h.facts.GetMember(ctx, q.In, q.Member)
	switch {
	case errors.Is(err, membership.ErrNotFound):
		return SignedInElsewhereRecipients{}, nil
	case err != nil:
		return SignedInElsewhereRecipients{}, fmt.Errorf("signed_in_elsewhere_recipients: membership: %w", err)
	}
	if m.PersonID != q.PersonID || !m.Status.IsCurrent() {
		return SignedInElsewhereRecipients{}, nil
	}
	tell, err := h.tell(ctx, q.In, m)
	if err != nil || len(tell) == 0 {
		return SignedInElsewhereRecipients{}, err
	}
	name, err := h.facts.PersonName(ctx, q.PersonID)
	if err != nil {
		return SignedInElsewhereRecipients{}, fmt.Errorf("signed_in_elsewhere_recipients: person: %w", err)
	}
	return SignedInElsewhereRecipients{Name: name, Tell: tell}, nil
}

// deactivators are the permissions of a member who may switch off or mark a member as left:
// identity.users.deactivate, or tenant.admin, which implies every permission
// (permission.implication; the Company Owner holds only it).
func deactivators() []string {
	p := permission.IdentityPermissions
	return []string{p.Users.Deactivate, p.Meta.TenantAdmin}
}

// tell is who in the company is told: its deactivate holders and m's Active manager, once each,
// never m.
func (h SignedInElsewhereRecipientsHandler) tell(ctx context.Context, in tenancy.ID, m SignedInElsewhereMember) ([]memberid.ID, error) {
	holders, err := h.facts.ActiveMembershipsHoldingAny(ctx, in, deactivators())
	if err != nil {
		return nil, fmt.Errorf("signed_in_elsewhere_recipients: holders: %w", err)
	}
	out := make([]memberid.ID, 0, len(holders)+1)
	add := func(id memberid.ID) {
		if id != m.ID && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	for _, id := range holders {
		add(id)
	}
	if m.ReportsTo.IsZero() {
		return out, nil
	}
	boss, err := h.facts.GetMember(ctx, in, m.ReportsTo)
	switch {
	case errors.Is(err, membership.ErrNotFound):
		return out, nil
	case err != nil:
		return nil, fmt.Errorf("signed_in_elsewhere_recipients: manager: %w", err)
	}
	if boss.Status == membership.StatusActive {
		add(boss.ID)
	}
	return out, nil
}
