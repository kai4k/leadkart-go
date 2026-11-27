package ports_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/rolehierarchy/rolehierarchytest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// holderCounts is a fixed answer for the active holders of each role.
type holderCounts map[role.ID]int

func (h holderCounts) CountActiveHolders(context.Context, tenant.ID) (map[role.ID]int, error) {
	return h, nil
}

func (h holderCounts) CountActiveHoldersOf(_ context.Context, _ tenant.ID, id role.ID) (int, error) {
	return h[id], nil
}

// singleRoleOnly answers the one-role count and refuses the company-wide grouped one.
type singleRoleOnly struct{ holderCounts }

func (singleRoleOnly) CountActiveHolders(context.Context, tenant.ID) (map[role.ID]int, error) {
	return nil, errors.New("the grouped count of every role was asked for one role")
}

// RG2-M12: GET /roles/{id} counts the holders of that one role, never every role of the company.
func TestRoles_DetailCountsOnlyItsOwnHolders(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	roles := bodyRoles(t, map[string]int{azRole: 60})
	edges := rolehierarchytest.NewFakeRepository()
	var a app.Application
	a.Queries.GetRole = query.NewGetRoleHandler(roles, edges)
	a.Queries.CountRoleHolders = query.NewCountRoleHoldersHandler(singleRoleOnly{holderCounts{role.ID(azRole): 4}})
	rec := azServeApp(t, a, azClaims(p.Roles.View, p.Users.View), http.MethodGet, "/api/v1/roles/"+azRole, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d %s", rec.Code, rec.Body.String())
	}
	var one struct {
		MemberCount *int `json:"member_count"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &one); err != nil || one.MemberCount == nil || *one.MemberCount != 4 {
		t.Fatalf("member_count = %v, %v; want 4", one.MemberCount, err)
	}
}

// C4-1: each role carries how many active members hold it, to a caller who may read the roster.
func TestRoles_MemberCountFollowsTheRosterGate(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	build := func(t *testing.T) app.Application {
		t.Helper()
		roles := bodyRoles(t, map[string]int{azRole: 60})
		edges := rolehierarchytest.NewFakeRepository()
		var a app.Application
		a.Queries.GetRole = query.NewGetRoleHandler(roles, edges)
		a.Queries.ListRoles = query.NewListRolesHandler(roles, edges)
		a.Queries.CountRoleHolders = query.NewCountRoleHoldersHandler(holderCounts{role.ID(azRole): 3})
		return a
	}
	memberCount := func(t *testing.T, body []byte, list bool) (int, bool) {
		t.Helper()
		var one struct {
			MemberCount *int `json:"member_count"`
		}
		if list {
			var l struct {
				Roles []struct {
					MemberCount *int `json:"member_count"`
				} `json:"roles"`
			}
			if err := json.Unmarshal(body, &l); err != nil || len(l.Roles) != 1 {
				t.Fatalf("list body: %v %s", err, body)
			}
			one = l.Roles[0]
		} else if err := json.Unmarshal(body, &one); err != nil {
			t.Fatalf("role body: %v %s", err, body)
		}
		if one.MemberCount == nil {
			return 0, false
		}
		return *one.MemberCount, true
	}

	for _, route := range []struct {
		name, path string
		list       bool
	}{{"list", "/api/v1/roles", true}, {"detail", "/api/v1/roles/" + azRole, false}} {
		t.Run(route.name+" with users.view", func(t *testing.T) {
			t.Parallel()
			rec := azServeApp(t, build(t), azClaims(p.Roles.View, p.Users.View), http.MethodGet, route.path, "")
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d %s", rec.Code, rec.Body.String())
			}
			if n, ok := memberCount(t, rec.Body.Bytes(), route.list); !ok || n != 3 {
				t.Errorf("member_count = %d (present %v), want 3", n, ok)
			}
		})
		t.Run(route.name+" without users.view", func(t *testing.T) {
			t.Parallel()
			rec := azServeApp(t, build(t), azClaims(p.Roles.View), http.MethodGet, route.path, "")
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d %s", rec.Code, rec.Body.String())
			}
			if _, ok := memberCount(t, rec.Body.Bytes(), route.list); ok {
				t.Errorf("member_count present for a caller without identity.users.view: %s", rec.Body.String())
			}
		})
	}
}

// A role nobody holds still says 0 to a caller who may read the count.
func TestRoles_MemberCountIsZeroForAnUnheldRole(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	roles := bodyRoles(t, map[string]int{azRole: 60})
	var a app.Application
	a.Queries.GetRole = query.NewGetRoleHandler(roles, rolehierarchytest.NewFakeRepository())
	a.Queries.CountRoleHolders = query.NewCountRoleHoldersHandler(holderCounts{})
	rec := azServeApp(t, a, azClaims(p.Roles.View, p.Users.View), http.MethodGet, "/api/v1/roles/"+azRole, "")
	var got struct {
		MemberCount *int `json:"member_count"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.MemberCount == nil || *got.MemberCount != 0 {
		t.Errorf("body %s (%v), want member_count 0", rec.Body.String(), err)
	}
}
