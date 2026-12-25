package bridges

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
)

// TaskMembers binds Tasks' membership probe (is this member still with the company: Active or Inactive,
// not Left, ADR 0079) to Identity's IsCurrentMemberHandler: the one probe CRM and Tasks ask too.
type TaskMembers struct {
	Query identityquery.IsCurrentMemberHandler
	Tree  reportingAncestors
}

type reportingAncestors interface {
	Ancestors(ctx context.Context, tenantID tenancy.ID, memberID string) ([]hierarchy.Node, error)
}

// ManagerOf satisfies the Tasks command.MembershipReader: the direct manager, unless that one has left.
func (m TaskMembers) ManagerOf(ctx context.Context, tenantID tenancy.ID, membershipID string) (string, error) {
	nodes, err := m.Tree.Ancestors(ctx, tenantID, membershipID)
	if err != nil {
		return "", err
	}
	for _, n := range nodes {
		if n.Depth == 1 && !n.Left {
			return n.ID, nil
		}
	}
	return "", nil
}

// ExistsCurrentInTenant satisfies the Tasks command.MembershipReader.
func (m TaskMembers) ExistsCurrentInTenant(ctx context.Context, tenantID tenancy.ID, membershipID string) (bool, error) {
	return m.Query.Handle(ctx, identityquery.IsCurrentMemberQuery{TenantID: tenantID, MemberID: memberid.ID(membershipID)})
}

// WorkPermissions binds, for a leaver's hand-over (ADR 0077, LVR-I6), the CRM and Tasks questions "may
// this member work leads / tasks now" to Identity's MayWorkHandler, which owns both facts and the rule.
type WorkPermissions struct {
	Query identityquery.MayWorkHandler
}

// MayWorkLeads satisfies the CRM command.LeadWorkAuthorizer.
func (p WorkPermissions) MayWorkLeads(ctx context.Context, tenantID tenancy.ID, member string) (bool, error) {
	return p.mayWork(ctx, tenantID, member, identityquery.WorkLeads)
}

// MayWorkTasks satisfies the Tasks command.TaskWorkAuthorizer.
func (p WorkPermissions) MayWorkTasks(ctx context.Context, tenantID tenancy.ID, member string) (bool, error) {
	return p.mayWork(ctx, tenantID, member, identityquery.WorkTasks)
}

func (p WorkPermissions) mayWork(ctx context.Context, tenantID tenancy.ID, member string, kind identityquery.WorkKind) (bool, error) {
	return p.Query.Handle(ctx, identityquery.MayWorkQuery{TenantID: tenantID, Member: memberid.ID(member), Kind: kind})
}
