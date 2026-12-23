package query_test

import (
	"context"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

type fixedHolderCounts map[role.ID]int

func (f fixedHolderCounts) CountActiveHolders(context.Context, tenancy.ID) (map[role.ID]int, error) {
	return f, nil
}
func (f fixedHolderCounts) CountActiveHoldersOf(_ context.Context, _ tenancy.ID, id role.ID) (int, error) {
	return f[id], nil
}

func TestCountRoleHolders_HandleOnePicksTheAskedRole(t *testing.T) {
	t.Parallel()
	const other, unseen = role.ID("other-role"), role.ID("unseen-role")
	h := query.NewCountRoleHoldersHandler(fixedHolderCounts{testRoleID: 3, other: 7})
	for _, tc := range []struct {
		id   role.ID
		want int
	}{{testRoleID, 3}, {other, 7}, {unseen, 0}} {
		if got, err := h.HandleOne(t.Context(), testTenantID, tc.id); err != nil || got != tc.want {
			t.Errorf("HandleOne(%s) = %d, %v; want %d", tc.id, got, err, tc.want)
		}
	}
}

func TestCountRoleHolders_RefusesAZeroTenantOrRole(t *testing.T) {
	t.Parallel()
	h := query.NewCountRoleHoldersHandler(fixedHolderCounts{testRoleID: 3})
	if _, err := h.Handle(t.Context(), ""); err == nil {
		t.Error("a zero tenant is refused")
	}
	if _, err := h.HandleOne(t.Context(), testTenantID, ""); err == nil {
		t.Error("a zero role is refused")
	}
	if _, err := h.HandleOne(t.Context(), "", testRoleID); err == nil {
		t.Error("a zero tenant is refused for one role")
	}
}
