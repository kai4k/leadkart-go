package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// EmailChangeApproverReadModel is what the approver rule reads: LeadKart's own tenant (zero while
// there is none: a fresh environment before cmd/bootstrap, when no request is a staff member's),
// the Active holders of permissions with their rank, and a tenant's Active super users.
type EmailChangeApproverReadModel interface {
	PlatformTenantID(ctx context.Context) (tenancy.ID, error)
	ActiveHoldersWithRank(ctx context.Context, tenantID tenancy.ID, permissions []string) ([]RankedHolder, error)
	ActiveSuperUsers(ctx context.Context, tenantID tenancy.ID) ([]memberid.ID, error)
}

// EmailChangeApproversQuery asks who is told of a request to change Requester's sign-in email in
// TenantID. Staff asks for the request LeadKart staff decide (the company's own approvers are the
// default).
type EmailChangeApproversQuery struct {
	TenantID      tenancy.ID
	Requester     memberid.ID
	RequesterRank int
	Staff         bool
}

// EmailChangeApprovers is who is told, and the tenant they decide in (the platform tenant for a
// staff request, the company for a company one).
type EmailChangeApprovers struct {
	TenantID  tenancy.ID
	Approvers []memberid.ID
}

// EmailChangeApproversHandler serves Notifications who decides an email-change request (ADR 0078,
// review ACR-I4). Identity owns the rule ([emailchange.CompanyApprovers], [emailchange.StaffApprovers]
// over the authority ranks); one to three reads per request.
type EmailChangeApproversHandler struct{ facts EmailChangeApproverReadModel }

// NewEmailChangeApproversHandler wires the handler.
func NewEmailChangeApproversHandler(f EmailChangeApproverReadModel) EmailChangeApproversHandler {
	if f == nil {
		panic("query: NewEmailChangeApproversHandler facts required")
	}
	return EmailChangeApproversHandler{facts: f}
}

// Handle answers the approvers of the request.
func (h EmailChangeApproversHandler) Handle(ctx context.Context, q EmailChangeApproversQuery) (EmailChangeApprovers, error) {
	if q.TenantID.IsZero() || q.Requester.IsZero() {
		return EmailChangeApprovers{}, errors.New("email_change_approvers: tenant id and requester required")
	}
	platform, err := h.facts.PlatformTenantID(ctx)
	if err != nil {
		return EmailChangeApprovers{}, fmt.Errorf("email_change_approvers: platform tenant: %w", err)
	}
	if q.Staff {
		return h.staff(ctx, q, platform)
	}
	p := permission.IdentityPermissions
	holders, err := h.facts.ActiveHoldersWithRank(ctx, q.TenantID, []string{p.Users.Update, p.Meta.TenantAdmin})
	if err != nil {
		return EmailChangeApprovers{}, fmt.Errorf("email_change_approvers: holders: %w", err)
	}
	inPlatform := !platform.IsZero() && platform == q.TenantID
	supers, err := h.supers(ctx, q.TenantID, inPlatform)
	if err != nil {
		return EmailChangeApprovers{}, err
	}
	return EmailChangeApprovers{TenantID: q.TenantID, Approvers: emailchange.CompanyApprovers(holdersOf(holders), q.Requester, q.RequesterRank, inPlatform, supers)}, nil
}

func (h EmailChangeApproversHandler) staff(ctx context.Context, q EmailChangeApproversQuery, platform tenancy.ID) (EmailChangeApprovers, error) {
	if platform.IsZero() {
		return EmailChangeApprovers{}, fmt.Errorf("email_change_approvers: platform tenant: %w", tenant.ErrNotFound)
	}
	holders, err := h.facts.ActiveHoldersWithRank(ctx, platform, []string{permission.IdentityPermissions.Platform.UsersManage})
	if err != nil {
		return EmailChangeApprovers{}, fmt.Errorf("email_change_approvers: staff: %w", err)
	}
	own := q.TenantID == platform
	supers, err := h.supers(ctx, platform, own)
	if err != nil {
		return EmailChangeApprovers{}, err
	}
	return EmailChangeApprovers{TenantID: platform, Approvers: emailchange.StaffApprovers(holdersOf(holders), q.Requester, own, supers)}, nil
}

// supers reads the tenant's super users only when the rule needs them.
func (h EmailChangeApproversHandler) supers(ctx context.Context, tenantID tenancy.ID, needed bool) ([]memberid.ID, error) {
	if !needed {
		return nil, nil
	}
	s, err := h.facts.ActiveSuperUsers(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("email_change_approvers: super users: %w", err)
	}
	return s, nil
}

func holdersOf(rs []RankedHolder) []emailchange.Holder {
	out := make([]emailchange.Holder, len(rs))
	for i, r := range rs {
		out[i] = emailchange.Holder{ID: r.ID, Rank: r.Rank}
	}
	return out
}
