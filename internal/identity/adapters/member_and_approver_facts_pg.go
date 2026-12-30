// member_and_approver_facts_pg.go — the read models other modules' questions to Identity ask, over the existing
// repositories: no SQL of their own.
package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/permissions"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// WorkMembers implements [query.WorkMemberReader]: a member and the permissions they effectively hold.
type WorkMembers struct {
	memberships membership.Repository
	persons     person.Repository
	resolver    *permissions.Resolver
}

// NewWorkMembers wires the adapter.
func NewWorkMembers(m membership.Repository, p person.Repository, r *permissions.Resolver) *WorkMembers {
	if m == nil || p == nil || r == nil {
		panic("adapters: NewWorkMembers memberships, persons and resolver required")
	}
	return &WorkMembers{memberships: m, persons: p, resolver: r}
}

var _ query.WorkMemberReader = (*WorkMembers)(nil)

// GetWorkMember satisfies [query.WorkMemberReader].
func (w *WorkMembers) GetWorkMember(ctx context.Context, tenantID tenancy.ID, id memberid.ID) (query.WorkMember, error) {
	ctx = tenancy.WithID(ctx, tenancy.ID(tenantID.String()))
	m, err := w.memberships.GetByID(ctx, tenantID, id)
	if err != nil {
		return query.WorkMember{}, err
	}
	p, err := w.persons.GetByID(ctx, m.PersonID())
	if err != nil {
		return query.WorkMember{}, fmt.Errorf("read the person: %w", err)
	}
	if !m.MayAct(p) {
		return query.WorkMember{}, nil
	}
	held, err := w.resolver.ResolveForLoaded(ctx, m)
	if err != nil {
		return query.WorkMember{}, fmt.Errorf("resolve: %w", err)
	}
	names := make([]string, 0, len(held))
	for _, h := range held {
		names = append(names, h.Name())
	}
	return query.WorkMember{Active: true, Permissions: names}, nil
}

// EmailChangeApproverFacts implements [query.EmailChangeApproverReadModel] over the holder reader
// and the tenant repository.
type EmailChangeApproverFacts struct {
	*PermissionHolderReader
	tenants interface {
		GetBySlug(ctx context.Context, s slug.Slug) (*tenant.Tenant, error)
	}
}

// NewEmailChangeApproverFacts wires the adapter.
func NewEmailChangeApproverFacts(h *PermissionHolderReader, t *TenantRepository) *EmailChangeApproverFacts {
	if h == nil || t == nil {
		panic("adapters: NewEmailChangeApproverFacts holders and tenants required")
	}
	return &EmailChangeApproverFacts{PermissionHolderReader: h, tenants: t}
}

var _ query.EmailChangeApproverReadModel = (*EmailChangeApproverFacts)(nil)

// PlatformTenantID is LeadKart's own tenant, or zero while there is none.
func (f *EmailChangeApproverFacts) PlatformTenantID(ctx context.Context) (tenancy.ID, error) {
	s, err := slug.New(tenancy.PlatformSlug)
	if err != nil {
		return "", err
	}
	t, err := f.tenants.GetBySlug(ctx, s)
	switch {
	case errors.Is(err, tenant.ErrNotFound):
		return "", nil
	case err != nil:
		return "", err
	}
	return t.ID(), nil
}

// SignedInElsewhereFacts implements [query.SignedInElsewhereReadModel].
type SignedInElsewhereFacts struct {
	*PermissionHolderReader
	memberships membership.Repository
	persons     person.Repository
}

// NewSignedInElsewhereFacts wires the adapter.
func NewSignedInElsewhereFacts(h *PermissionHolderReader, m membership.Repository, p person.Repository) *SignedInElsewhereFacts {
	if h == nil || m == nil || p == nil {
		panic("adapters: NewSignedInElsewhereFacts holders, memberships and persons required")
	}
	return &SignedInElsewhereFacts{PermissionHolderReader: h, memberships: m, persons: p}
}

var _ query.SignedInElsewhereReadModel = (*SignedInElsewhereFacts)(nil)

// GetMember satisfies [query.SignedInElsewhereReadModel].
func (f *SignedInElsewhereFacts) GetMember(ctx context.Context, tenantID tenancy.ID, id memberid.ID) (query.SignedInElsewhereMember, error) {
	m, err := f.memberships.GetByID(ctx, tenantID, id)
	if err != nil {
		return query.SignedInElsewhereMember{}, err
	}
	return query.SignedInElsewhereMember{ID: m.ID(), PersonID: m.PersonID(), Status: m.Status(), ReportsTo: m.ReportsTo()}, nil
}

// PersonName satisfies [query.SignedInElsewhereReadModel].
func (f *SignedInElsewhereFacts) PersonName(ctx context.Context, id person.ID) (string, error) {
	p, err := f.persons.GetByID(ctx, id)
	if err != nil {
		return "", err
	}
	return p.DisplayName(), nil
}

// MemberStatuses implements [query.ActiveMemberReader]: one member's status in a company, as far as they can be told
// anything: a person who is globally suspended or switched off reads as Inactive whatever the membership says.
type MemberStatuses struct {
	memberships membership.Repository
	persons     person.Repository
}

// NewMemberStatuses wires the adapter.
func NewMemberStatuses(m membership.Repository, p person.Repository) *MemberStatuses {
	if m == nil || p == nil {
		panic("adapters: NewMemberStatuses memberships and persons required")
	}
	return &MemberStatuses{memberships: m, persons: p}
}

var _ query.ActiveMemberReader = (*MemberStatuses)(nil)

// MemberStatus satisfies [query.ActiveMemberReader]: [membership.ErrNotFound] for a member the company does not have.
func (s *MemberStatuses) MemberStatus(ctx context.Context, tenantID tenancy.ID, id memberid.ID) (membership.Status, error) {
	ctx = tenancy.WithID(ctx, tenancy.ID(tenantID.String()))
	m, err := s.memberships.GetByID(ctx, tenantID, id)
	if err != nil {
		return membership.StatusUnknown, err
	}
	if m.Status() != membership.StatusActive {
		return m.Status(), nil
	}
	p, err := s.persons.GetByID(ctx, m.PersonID())
	if err != nil {
		return membership.StatusUnknown, err
	}
	if !m.MayAct(p) {
		return membership.StatusInactive, nil
	}
	return m.Status(), nil
}
