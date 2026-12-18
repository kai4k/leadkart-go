package query_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

type memberStatuses map[membership.ID]membership.Status

func (m memberStatuses) MemberStatus(_ context.Context, _ tenant.ID, id membership.ID) (membership.Status, error) {
	s, ok := m[id]
	if !ok {
		return membership.StatusUnknown, membership.ErrNotFound
	}
	return s, nil
}

func TestIsActiveMember_OnlyAnActiveMemberIs(t *testing.T) {
	t.Parallel()
	const active, off, left, unknown = membership.ID("01923400-0000-7000-8000-00000000a001"), membership.ID("01923400-0000-7000-8000-00000000a002"), membership.ID("01923400-0000-7000-8000-00000000a003"), membership.ID("01923400-0000-7000-8000-00000000a004")
	h := query.NewIsActiveMemberHandler(memberStatuses{active: membership.StatusActive, off: membership.StatusInactive, left: membership.StatusLeft})
	const tid = tenant.ID("01923400-0000-7000-8000-00000000a000")
	for member, want := range map[membership.ID]bool{active: true, off: false, left: false, unknown: false} {
		got, err := h.Handle(t.Context(), query.IsActiveMemberQuery{TenantID: tid, Member: member})
		require.NoError(t, err)
		require.Equal(t, want, got, member)
	}
	_, err := h.Handle(t.Context(), query.IsActiveMemberQuery{TenantID: tid})
	require.Error(t, err)
}
