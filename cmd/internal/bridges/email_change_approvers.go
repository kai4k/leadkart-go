package bridges

import (
	"context"

	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
)

// EmailChangeApprovers binds the Notifications port of the email-change approvers (ADR 0078, review
// ACR-I4) to Identity's EmailChangeApproversHandler, which owns the rule: who decides a company's
// request, who decides a staff one, and the platform tenant's super-user exception.
type EmailChangeApprovers struct {
	Query identityquery.EmailChangeApproversHandler
}

var _ notificationscommand.EmailChangeApproverResolver = EmailChangeApprovers{}

// CompanyEmailChangeApprovers satisfies [notificationscommand.EmailChangeApproverResolver].
func (b EmailChangeApprovers) CompanyEmailChangeApprovers(ctx context.Context, tenantID tenant.ID, requester membership.ID, requesterRank int) ([]membership.ID, error) {
	got, err := b.Query.Handle(ctx, identityquery.EmailChangeApproversQuery{TenantID: tenantID, Requester: requester, RequesterRank: requesterRank})
	return got.Approvers, err
}

// StaffEmailChangeApprovers satisfies [notificationscommand.EmailChangeApproverResolver].
func (b EmailChangeApprovers) StaffEmailChangeApprovers(ctx context.Context, tenantID tenant.ID, requester membership.ID) (tenant.ID, []membership.ID, error) {
	got, err := b.Query.Handle(ctx, identityquery.EmailChangeApproversQuery{TenantID: tenantID, Requester: requester, Staff: true})
	return got.TenantID, got.Approvers, err
}
