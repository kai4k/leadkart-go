package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// CurrentMemberReader is the read model of "is this member still with the company": a member of
// the tenant who is Active or Inactive, not Left (ADR 0079). The reporting-tree adapter answers it
// on the member's own row.
type CurrentMemberReader interface {
	IsCurrentMember(ctx context.Context, tenantID tenancy.ID, memberID string) (bool, error)
}

// IsCurrentMemberQuery asks whether MemberID is a current member of TenantID.
type IsCurrentMemberQuery struct {
	TenantID tenant.ID
	MemberID membership.ID
}

// IsCurrentMemberHandler serves Tasks (and the other modules that hold a member id) the one probe of
// whether it still names someone with the company.
type IsCurrentMemberHandler struct{ members CurrentMemberReader }

// NewIsCurrentMemberHandler wires the handler.
func NewIsCurrentMemberHandler(m CurrentMemberReader) IsCurrentMemberHandler {
	if m == nil {
		panic("query: NewIsCurrentMemberHandler members required")
	}
	return IsCurrentMemberHandler{members: m}
}

// Handle answers whether the member is a current one of the company.
func (h IsCurrentMemberHandler) Handle(ctx context.Context, q IsCurrentMemberQuery) (bool, error) {
	if q.TenantID.IsZero() || q.MemberID.IsZero() {
		return false, errors.New("is_current_member: tenant id and member id required")
	}
	ok, err := h.members.IsCurrentMember(ctx, tenancy.ID(q.TenantID.String()), q.MemberID.String())
	if err != nil {
		return false, fmt.Errorf("is_current_member: %w", err)
	}
	return ok, nil
}
