package bridges

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
)

// PlatformTenants finds LeadKart's own tenant by its slug (Identity).
type PlatformTenants interface {
	GetBySlug(ctx context.Context, s slug.Slug) (*tenant.Tenant, error)
}

// platformSlug is LeadKart's own tenant (cmd/bootstrap seeds it).
const platformSlug = "platform"

// EmailChangeApprovers binds the Notifications port of the email-change approvers (ADR 0078,
// review ACR-I4) to Identity reads: the active holders of the sign-in permission with their
// ranks, kept to those the credential rule lets decide ([authority.Actor.MayManageCredentials]:
// the Administrator tier, strictly above the requester); and, for a request staff decide, the
// platform tenant's holders of platform.users.manage. One or two reads per request.
type EmailChangeApprovers struct {
	Holders RankedHolders
	Tenants PlatformTenants
}

var _ notificationscommand.EmailChangeApproverResolver = EmailChangeApprovers{}

// CompanyEmailChangeApprovers satisfies [notificationscommand.EmailChangeApproverResolver].
func (b EmailChangeApprovers) CompanyEmailChangeApprovers(ctx context.Context, tenantID tenant.ID, requester membership.ID, requesterRank int) ([]membership.ID, error) {
	p := permission.IdentityPermissions
	holders, err := b.Holders.ActiveHoldersWithRank(ctx, tenantID, []string{p.Users.Update, p.Meta.TenantAdmin})
	if err != nil {
		return nil, fmt.Errorf("email change approvers: holders: %w", err)
	}
	out := []membership.ID{}
	for _, h := range holders {
		if h.ID != requester && h.Rank <= authority.RankAdmin.Int() && h.Rank < requesterRank {
			out = append(out, h.ID)
		}
	}
	return out, nil
}

// StaffEmailChangeApprovers satisfies [notificationscommand.EmailChangeApproverResolver].
func (b EmailChangeApprovers) StaffEmailChangeApprovers(ctx context.Context) (tenant.ID, []membership.ID, error) {
	s, err := slug.New(platformSlug)
	if err != nil {
		return "", nil, fmt.Errorf("email change approvers: %w", err)
	}
	t, err := b.Tenants.GetBySlug(ctx, s)
	if err != nil {
		return "", nil, fmt.Errorf("email change approvers: platform tenant: %w", err)
	}
	holders, err := b.Holders.ActiveHoldersWithRank(ctx, t.ID(), []string{permission.IdentityPermissions.Platform.UsersManage})
	if err != nil {
		return "", nil, fmt.Errorf("email change approvers: staff: %w", err)
	}
	out := make([]membership.ID, 0, len(holders))
	for _, h := range holders {
		out = append(out, h.ID)
	}
	return t.ID(), out, nil
}
