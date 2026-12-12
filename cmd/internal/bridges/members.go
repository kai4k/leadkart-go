package bridges

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/permissions"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// CurrentMemberDirectory is the one "is this member still with the company" probe (Active or
// Inactive, not Left, ADR 0079) (the shared
// reporting-tree reader, identity/adapters ReportingTreePG, answers it on the member's own row).
type CurrentMemberDirectory interface {
	IsCurrentMember(ctx context.Context, tenantID tenancy.ID, memberID string) (bool, error)
}

// TaskMembers binds Tasks' membership probe to the shared directory the CRM asks too: the one
// adapter both binaries wire (LVR-M10), instead of a copy per binary.
type TaskMembers struct {
	Directory CurrentMemberDirectory
}

// ExistsCurrentInTenant satisfies the Tasks command.MembershipReader.
func (m TaskMembers) ExistsCurrentInTenant(ctx context.Context, tenantID tenant.ID, membershipID string) (bool, error) {
	return m.Directory.IsCurrentMember(ctx, tenancy.ID(tenantID.String()), membershipID)
}

// WorkPermissions answers, for a leaver's hand-over (ADR 0077, LVR-I6), whether a member may work
// leads or tasks now: an active member of the company whose effective permissions (roles and
// overrides, tenant.admin implying what it implies, [permission.Holds]) include crm.leads.manage or
// tasks.work_items.manage. Identity owns both facts; CRM and Tasks ask through their own ports.
type WorkPermissions struct {
	Memberships membership.Repository
	Resolver    *permissions.Resolver
}

// MayWorkLeads satisfies the CRM command.LeadWorkAuthorizer.
func (p WorkPermissions) MayWorkLeads(ctx context.Context, tenantID tenant.ID, member string) (bool, error) {
	return p.mayWork(ctx, tenantID, member, permission.IdentityPermissions.Crm.Leads.Manage)
}

// MayWorkTasks satisfies the Tasks command.TaskWorkAuthorizer.
func (p WorkPermissions) MayWorkTasks(ctx context.Context, tenantID tenant.ID, member string) (bool, error) {
	return p.mayWork(ctx, tenantID, member, permission.IdentityPermissions.Tasks.WorkItems.Manage)
}

func (p WorkPermissions) mayWork(ctx context.Context, tenantID tenant.ID, member, name string) (bool, error) {
	ctx = tenancy.WithID(ctx, tenancy.ID(tenantID.String()))
	m, err := p.Memberships.GetByID(ctx, tenantID, membership.ID(member))
	if errors.Is(err, membership.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("work permissions: load member: %w", err)
	}
	if m.Status() != membership.StatusActive {
		return false, nil
	}
	held, err := p.Resolver.ResolveForLoaded(ctx, m)
	if err != nil {
		return false, fmt.Errorf("work permissions: resolve: %w", err)
	}
	names := make([]string, 0, len(held))
	for _, h := range held {
		names = append(names, h.Name())
	}
	return permission.Holds(names, name), nil
}
