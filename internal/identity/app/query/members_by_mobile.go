package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// MemberMobileReader answers the current members (not Left) of one company holding each mobile; the
// membership repository answers it on the partial unique index.
type MemberMobileReader interface {
	ListCurrentByMobiles(ctx context.Context, tenantID tenant.ID, mobiles []string) (map[string]membership.ID, error)
}

// CurrentMembersByMobileQuery asks which current member of TenantID holds each of Mobiles (E.164).
type CurrentMembersByMobileQuery struct {
	TenantID tenant.ID
	Mobiles  []string
}

// CurrentMembersByMobileHandler serves CRM the owner match of imported customers (lane OW): which
// current member holds an owner mobile. A member who left holds none; another company's never answer.
type CurrentMembersByMobileHandler struct{ members MemberMobileReader }

// NewCurrentMembersByMobileHandler wires the handler.
func NewCurrentMembersByMobileHandler(m MemberMobileReader) CurrentMembersByMobileHandler {
	if m == nil {
		panic("query: NewCurrentMembersByMobileHandler members required")
	}
	return CurrentMembersByMobileHandler{members: m}
}

// Handle answers the holder of each mobile that has one; a key that is no E.164 mobile names nobody
// and is never asked, and no mobile asks nothing.
func (h CurrentMembersByMobileHandler) Handle(ctx context.Context, q CurrentMembersByMobileQuery) (map[string]membership.ID, error) {
	if q.TenantID.IsZero() {
		return nil, errors.New("current_members_by_mobile: tenant id required")
	}
	asked := make([]string, 0, len(q.Mobiles))
	for _, m := range q.Mobiles {
		if parsed, err := membership.ParseMobile(m); err == nil && parsed != "" && parsed == m {
			asked = append(asked, m)
		}
	}
	if len(asked) == 0 {
		return map[string]membership.ID{}, nil
	}
	out, err := h.members.ListCurrentByMobiles(ctx, q.TenantID, asked)
	if err != nil {
		return nil, fmt.Errorf("current_members_by_mobile: %w", err)
	}
	return out, nil
}
