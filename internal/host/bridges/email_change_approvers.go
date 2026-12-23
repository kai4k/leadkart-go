package bridges

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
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
func (b EmailChangeApprovers) CompanyEmailChangeApprovers(ctx context.Context, tenantID tenancy.ID, requester memberid.ID, requesterRank int) ([]memberid.ID, error) {
	got, err := b.Query.Handle(ctx, identityquery.EmailChangeApproversQuery{TenantID: tenantID, Requester: requester, RequesterRank: requesterRank})
	return got.Approvers, err
}

// StaffEmailChangeApprovers satisfies [notificationscommand.EmailChangeApproverResolver].
func (b EmailChangeApprovers) StaffEmailChangeApprovers(ctx context.Context, tenantID tenancy.ID, requester memberid.ID) (tenancy.ID, []memberid.ID, error) {
	got, err := b.Query.Handle(ctx, identityquery.EmailChangeApproversQuery{TenantID: tenantID, Requester: requester, Staff: true})
	return got.TenantID, got.Approvers, err
}
