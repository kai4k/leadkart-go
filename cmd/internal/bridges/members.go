package bridges

import (
	"context"

	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// TaskMembers binds Tasks' membership probe (is this member still with the company: Active or Inactive,
// not Left, ADR 0079) to Identity's IsCurrentMemberHandler: the one probe CRM and Tasks ask too.
type TaskMembers struct {
	Query identityquery.IsCurrentMemberHandler
}

// ExistsCurrentInTenant satisfies the Tasks command.MembershipReader.
func (m TaskMembers) ExistsCurrentInTenant(ctx context.Context, tenantID tenant.ID, membershipID string) (bool, error) {
	return m.Query.Handle(ctx, identityquery.IsCurrentMemberQuery{TenantID: tenantID, MemberID: membership.ID(membershipID)})
}

// WorkPermissions binds, for a leaver's hand-over (ADR 0077, LVR-I6), the CRM and Tasks questions "may
// this member work leads / tasks now" to Identity's MayWorkHandler, which owns both facts and the rule.
type WorkPermissions struct {
	Query identityquery.MayWorkHandler
}

// MayWorkLeads satisfies the CRM command.LeadWorkAuthorizer.
func (p WorkPermissions) MayWorkLeads(ctx context.Context, tenantID tenant.ID, member string) (bool, error) {
	return p.mayWork(ctx, tenantID, member, identityquery.WorkLeads)
}

// MayWorkTasks satisfies the Tasks command.TaskWorkAuthorizer.
func (p WorkPermissions) MayWorkTasks(ctx context.Context, tenantID tenant.ID, member string) (bool, error) {
	return p.mayWork(ctx, tenantID, member, identityquery.WorkTasks)
}

func (p WorkPermissions) mayWork(ctx context.Context, tenantID tenant.ID, member string, kind identityquery.WorkKind) (bool, error) {
	return p.Query.Handle(ctx, identityquery.MayWorkQuery{TenantID: tenantID, Member: membership.ID(member), Kind: kind})
}
