package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

// ActiveMemberReader is the read model of "is this member Active in the company": [membership.StatusActive], not
// Inactive (switched off) and not Left; a member the company does not have is not active.
type ActiveMemberReader interface {
	MemberStatus(ctx context.Context, tenantID tenancy.ID, id memberid.ID) (membership.Status, error)
}

// IsActiveMemberQuery asks whether Member is an Active member of TenantID.
type IsActiveMemberQuery struct {
	TenantID tenancy.ID
	Member   memberid.ID
}

// IsActiveMemberHandler serves Notifications (and the other modules that tell a person something) the one probe of
// whether the person can be told: a member who left, or who was switched off, is told nothing.
type IsActiveMemberHandler struct{ members ActiveMemberReader }

// NewIsActiveMemberHandler wires the handler.
func NewIsActiveMemberHandler(m ActiveMemberReader) IsActiveMemberHandler {
	if m == nil {
		panic("query: NewIsActiveMemberHandler members required")
	}
	return IsActiveMemberHandler{members: m}
}

// Handle answers whether the member is Active in the company.
func (h IsActiveMemberHandler) Handle(ctx context.Context, q IsActiveMemberQuery) (bool, error) {
	if q.TenantID.IsZero() || q.Member.IsZero() {
		return false, errors.New("is_active_member: tenant id and member id required")
	}
	status, err := h.members.MemberStatus(ctx, q.TenantID, q.Member)
	if errors.Is(err, membership.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("is_active_member: %w", err)
	}
	return status == membership.StatusActive, nil
}
