package bridges

import (
	"context"
	"errors"
	"fmt"
	"slices"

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

// SuperUsers lists the active members of a tenant who hold a live super-admin role: the
// token's is_super_user (Identity).
type SuperUsers interface {
	ActiveSuperUsers(ctx context.Context, tenantID tenant.ID) ([]membership.ID, error)
}

// platformSlug is LeadKart's own tenant (cmd/bootstrap seeds it).
const platformSlug = "platform"

// EmailChangeApprovers binds the Notifications port of the email-change approvers (ADR 0078,
// review ACR-I4) to Identity reads: the active holders of the sign-in permission with their
// ranks, kept to those the credential rule lets decide ([authority.Actor.MayManageCredentials]:
// the Administrator tier, strictly above the requester); and, for a request staff decide, the
// platform tenant's holders of platform.users.manage. In the platform tenant only a super user
// decides (the credential rule for a staff member's company request, the staff rule for a
// staff member's own request; re-review RR-M3), so only its super users are told. One to
// three reads per request.
type EmailChangeApprovers struct {
	Holders    RankedHolders
	Tenants    PlatformTenants
	SuperUsers SuperUsers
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
	platform, err := b.platformTenantID(ctx)
	if err != nil {
		return nil, err
	}
	if platform == tenantID {
		return b.onlySuperUsers(ctx, tenantID, out, requester)
	}
	return out, nil
}

// StaffEmailChangeApprovers satisfies [notificationscommand.EmailChangeApproverResolver].
func (b EmailChangeApprovers) StaffEmailChangeApprovers(ctx context.Context, tenantID tenant.ID, requester membership.ID) (tenant.ID, []membership.ID, error) {
	platform, err := b.platformTenantID(ctx)
	if err != nil {
		return "", nil, err
	}
	if platform.IsZero() {
		return "", nil, fmt.Errorf("email change approvers: platform tenant: %w", tenant.ErrNotFound)
	}
	holders, err := b.Holders.ActiveHoldersWithRank(ctx, platform, []string{permission.IdentityPermissions.Platform.UsersManage})
	if err != nil {
		return "", nil, fmt.Errorf("email change approvers: staff: %w", err)
	}
	out := make([]membership.ID, 0, len(holders))
	for _, h := range holders {
		out = append(out, h.ID)
	}
	if tenantID == platform {
		// A staff member's own request: another staff member's sign-in is a super user's.
		out, err = b.onlySuperUsers(ctx, platform, out, requester)
		if err != nil {
			return "", nil, err
		}
	}
	return platform, out, nil
}

// platformTenantID is LeadKart's own tenant, or zero while there is none (a fresh
// environment before cmd/bootstrap: then no request is a staff member's).
func (b EmailChangeApprovers) platformTenantID(ctx context.Context) (tenant.ID, error) {
	s, err := slug.New(platformSlug)
	if err != nil {
		return "", fmt.Errorf("email change approvers: %w", err)
	}
	t, err := b.Tenants.GetBySlug(ctx, s)
	switch {
	case errors.Is(err, tenant.ErrNotFound):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("email change approvers: platform tenant: %w", err)
	}
	return t.ID(), nil
}

// onlySuperUsers keeps the candidates of tenantID who are super users, never the requester.
func (b EmailChangeApprovers) onlySuperUsers(ctx context.Context, tenantID tenant.ID, candidates []membership.ID, requester membership.ID) ([]membership.ID, error) {
	if b.SuperUsers == nil {
		return nil, errors.New("email change approvers: super users not wired")
	}
	supers, err := b.SuperUsers.ActiveSuperUsers(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("email change approvers: super users: %w", err)
	}
	out := []membership.ID{}
	for _, id := range candidates {
		if id != requester && slices.Contains(supers, id) {
			out = append(out, id)
		}
	}
	return out, nil
}
