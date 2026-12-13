package query_test

import (
	"context"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

type fixedHolderCounts map[role.ID]int

func (f fixedHolderCounts) CountActiveHolders(context.Context, tenant.ID) (map[role.ID]int, error) {
	return f, nil
}
func (f fixedHolderCounts) CountActiveHoldersOf(_ context.Context, _ tenant.ID, id role.ID) (int, error) {
	return f[id], nil
}

func TestCountRoleHolders_OneGroupedReadAndTheSingleRole(t *testing.T) {
	t.Parallel()
	h := query.NewCountRoleHoldersHandler(fixedHolderCounts{testRoleID: 3})
	all, err := h.Handle(t.Context(), testTenantID)
	if err != nil || all[testRoleID] != 3 {
		t.Fatalf("got %v, %v", all, err)
	}
	one, err := h.HandleOne(t.Context(), testTenantID, testRoleID)
	if err != nil || one != 3 {
		t.Fatalf("got %d, %v", one, err)
	}
	if _, err := h.Handle(t.Context(), ""); err == nil {
		t.Error("a zero tenant is refused")
	}
	if _, err := h.HandleOne(t.Context(), testTenantID, ""); err == nil {
		t.Error("a zero role is refused")
	}
}
