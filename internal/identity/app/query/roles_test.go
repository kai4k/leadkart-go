package query_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/lifecycle"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role/roletest"
)

// An inactive role is hidden by default, listed on request, and counted whatever the filter (ADR 0073).
func TestListRoles_StatusFilterAndCounts(t *testing.T) {
	t.Parallel()
	repo := roletest.NewFakeRepository()
	for _, name := range []string{"Keep", "Off"} {
		r, err := role.New(role.ID(uuid.Must(uuid.NewV7()).String()), testTenantID, name, false, 60, false, testNow)
		if err != nil {
			t.Fatal(err)
		}
		if name == "Off" {
			if err := r.Deactivate("someone", testNow); err != nil {
				t.Fatal(err)
			}
		}
		if err := repo.Add(t.Context(), r); err != nil {
			t.Fatal(err)
		}
	}
	h := query.NewListRolesHandler(repo, nil)
	for status, want := range map[lifecycle.StatusFilter]int{"": 1, lifecycle.FilterInactive: 1, lifecycle.FilterAll: 2} {
		got, err := h.Handle(t.Context(), query.ListRolesQuery{TenantID: testTenantID, Status: status})
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Roles) != want || got.Counts != (lifecycle.Counts{Active: 1, Inactive: 1}) {
			t.Errorf("status %q: %d roles, counts %+v", status, len(got.Roles), got.Counts)
		}
		if want == 1 && (got.Roles[0].Name == "Off") != (status == lifecycle.FilterInactive) {
			t.Errorf("status %q: listed %q", status, got.Roles[0].Name)
		}
	}
}
