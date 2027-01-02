package ports_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
)

type pickerIndex struct {
	within []query.Within
	hits   []query.MemberHit
}

func (p *pickerIndex) SearchCurrentMembers(_ context.Context, _ tenancy.ID, _ string, _ int, within query.Within) ([]query.MemberHit, error) {
	p.within = append(p.within, within)
	return p.hits, nil
}

// A picker row and a resolved name carry no phone, email or person id.
func TestSearchAndNames_AnswerNothingButTheName(t *testing.T) {
	t.Parallel()
	a := app.Application{Queries: app.Queries{
		SearchMembers:      query.NewSearchMembersHandler(&pickerIndex{hits: []query.MemberHit{{MembershipID: azOther, DisplayName: "Ra", Designation: "Rep", Status: "active"}}}, nil),
		ResolveMemberNames: query.NewResolveMemberNamesHandler(oneName{}),
	}}
	p := permission.IdentityPermissions
	for path, want := range map[string][]string{
		"/api/v1/users/search?q=ra":          {"designation", "display_name", "membership_id", "status"},
		"/api/v1/users/names?ids=" + azOther: {"display_name", "id", "status"},
	} {
		rec := azServeApp(t, a, azClaims(p.Crm.Leads.Assign, p.Crm.Leads.ReadAll, p.Users.View), "GET", path, "")
		var body map[string][]map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body["members"])+len(body["names"]) != 1 {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		for _, row := range append(body["members"], body["names"]...) {
			if got := slices.Sorted(maps.Keys(row)); !slices.Equal(got, want) {
				t.Errorf("%s carries %v, want %v", path, got, want)
			}
		}
	}
}

type oneName struct{}

func (oneName) NamesOf(context.Context, tenancy.ID, []memberid.ID) ([]query.MemberName, error) {
	return []query.MemberName{{ID: azOther, DisplayName: "Ra", Status: "left"}}, nil
}

// The picker's ?for= names the kind of work: it needs that kind's assign permission, and the reach
// is read from that kind's scope permissions, never the other's.
func TestSearchMembers_PurposeDecidesPermissionAndReach(t *testing.T) {
	t.Parallel()
	leads, tasks := permission.IdentityPermissions.Crm.Leads, permission.IdentityPermissions.Tasks.WorkItems
	idx := &pickerIndex{}
	a := app.Application{Queries: app.Queries{SearchMembers: query.NewSearchMembersHandler(idx, nil)}}
	every := permission.IdentityPermissions.Tasks.WorkItems.AssignOutsideTeam
	c := azClaims(leads.Assign, tasks.Manage, tasks.ReadAll)
	get := func(path string, perms ...string) *httptest.ResponseRecorder {
		if len(perms) > 0 {
			return azServeApp(t, a, azClaims(perms...), "GET", path, "")
		}
		return azServeApp(t, a, c, "GET", path, "")
	}
	if rec := get("/api/v1/users/search?q=ra&for=orders"); rec.Code != http.StatusBadRequest {
		t.Errorf("unknown purpose = %d %s", rec.Code, rec.Body)
	}
	if rec := get("/api/v1/users/search?q=ra&for=tasks", leads.Assign); rec.Code != http.StatusForbidden {
		t.Errorf("tasks without tasks.manage or reassign = %d", rec.Code)
	}
	if rec := get("/api/v1/users/search?q=ra", tasks.Manage); rec.Code != http.StatusForbidden {
		t.Errorf("leads (default) without leads.assign = %d", rec.Code)
	}
	if rec := get("/api/v1/users/search?q=ra&for=tasks"); rec.Code != http.StatusOK {
		t.Fatalf("tasks = %d %s", rec.Code, rec.Body)
	}
	if len(idx.within) != 1 || !cmp.Equal(idx.within[0], query.Anyone(), cmp.AllowUnexported(query.Within{})) {
		t.Errorf("tasks read_all must search the whole company, got %+v", idx.within)
	}
	for _, perm := range []string{tasks.Manage, tasks.Reassign} {
		idx.within = nil
		rec := get("/api/v1/users/search?q=ra&for=tasks", perm, every)
		if rec.Code != http.StatusOK || len(idx.within) != 1 || !idx.within[0].Unrestricted() {
			t.Errorf("%s with assign_outside_team = %d %+v, want the whole company", perm, rec.Code, idx.within)
		}
	}
}

type noNames struct{}

func (noNames) NamesOf(context.Context, tenancy.ID, []memberid.ID) ([]query.MemberName, error) {
	return nil, nil
}

func TestMemberNames_IDListRefusals(t *testing.T) {
	t.Parallel()
	a := app.Application{Queries: app.Queries{ResolveMemberNames: query.NewResolveMemberNamesHandler(noNames{})}}
	tooMany := strings.TrimSuffix(strings.Repeat(azOther+",", query.MaxMemberNames+1), ",")
	for ids, code := range map[string]string{"": "ids_required", tooMany: "too_many_ids", azOther + ",nope": "invalid_ids"} {
		rec := azServeApp(t, a, azClaims(permission.IdentityPermissions.Users.View), "GET", "/api/v1/users/names?ids="+ids, "")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), code) {
			t.Errorf("want 400 %s, got %d %s", code, rec.Code, rec.Body)
		}
	}
}
