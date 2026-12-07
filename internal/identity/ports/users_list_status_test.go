package ports_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// statusPersons is bodyPersons that also answers the batched read of a list page.
type statusPersons struct{ bodyPersons }

func (s statusPersons) GetByIDs(ctx context.Context, ids []person.ID) (map[person.ID]*person.Person, error) {
	out := make(map[person.ID]*person.Person, len(ids))
	for _, id := range ids {
		p, err := s.GetByID(ctx, id)
		if err != nil {
			return nil, err
		}
		out[id] = p
	}
	return out, nil
}

var statusListNow = time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)

func statusListApp(t *testing.T, repo *membershiptest.FakeRepository, reader query.HandoverReader) app.Application {
	t.Helper()
	var a app.Application
	a.Queries.ListUsersPaged = query.NewListUsersPagedHandler(repo, statusPersons{})
	a.Queries.CountUsersByStatus = query.NewCountUsersByStatusHandler(repo)
	a.Queries.GetUser = query.NewGetUserHandler(repo, statusPersons{})
	a.Queries.GetHandover = query.NewGetHandoverHandler(reader, func() time.Time { return statusListNow })
	a.Queries.GetHandovers = query.NewGetHandoversHandler(reader, func() time.Time { return statusListNow })
	return a
}

func TestListUsers_StatusParameter(t *testing.T) {
	t.Parallel()
	repo := membershiptest.NewFakeRepository()
	newBodyMembership(t, repo, azOther)
	a := statusListApp(t, repo, &handoverProbe{})
	claims := azClaims(permission.IdentityPermissions.Users.View)

	rec := azServeApp(t, a, claims, http.MethodGet, "/api/v1/users?status=left", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("?status=left: %d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		StatusCounts map[string]int `json:"status_counts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.StatusCounts["active"] != 1 || body.StatusCounts["inactive"] != 0 || body.StatusCounts["left"] != 0 {
		t.Errorf("status_counts = %v, want active 1, inactive 0, left 0", body.StatusCounts)
	}

	rec = azServeApp(t, a, claims, http.MethodGet, "/api/v1/users?status=deleted", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("?status=deleted: %d, want 400", rec.Code)
	}
	var prob struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &prob); err != nil {
		t.Fatal(err)
	}
	if prob.Error != "invalid_status_filter" || prob.Message != "status must be one of active, inactive, left, all" {
		t.Errorf("problem = %+v", prob)
	}
}

// handoverProbe answers a hand-over for every member and counts the single reads.
type handoverProbe struct{ latest int }

func (p *handoverProbe) Latest(_ context.Context, _ tenant.ID, id membership.ID) (*query.HandoverView, error) {
	p.latest++
	return &query.HandoverView{ID: "h-" + id.String(), CreatedAt: statusListNow}, nil
}

func (p *handoverProbe) LatestOf(_ context.Context, _ tenant.ID, ids []membership.ID) (map[membership.ID]*query.HandoverView, error) {
	out := map[membership.ID]*query.HandoverView{}
	for _, id := range ids {
		out[id] = &query.HandoverView{ID: "h-" + id.String(), CreatedAt: statusListNow}
	}
	return out, nil
}

// Pre-flight F10: a hand-over belongs to a member who left; a switched-off member has none.
func TestReadUserDto_HandoverOnlyForLeft(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		move func(*membership.Membership) error
		want bool
	}{
		{"left", func(m *membership.Membership) error {
			return m.MarkLeft("left", membership.HandoverPlan{}, statusListNow)
		}, true},
		{"inactive", func(m *membership.Membership) error { return m.SwitchOff("away", statusListNow) }, false},
		{"active", func(*membership.Membership) error { return nil }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := membershiptest.NewFakeRepository()
			newBodyMembership(t, repo, azOther)
			m, err := repo.GetByID(t.Context(), tenant.ID(azTenant), membership.ID(azOther))
			if err != nil {
				t.Fatal(err)
			}
			if err := tc.move(m); err != nil {
				t.Fatal(err)
			}
			probe := &handoverProbe{}
			a := statusListApp(t, repo, probe)
			claims := azClaims(permission.IdentityPermissions.Users.View)
			one := azServeApp(t, a, claims, http.MethodGet, "/api/v1/users/"+azOther, "")
			if one.Code != http.StatusOK {
				t.Fatalf("GET user: %d %s", one.Code, one.Body.String())
			}
			if got := probe.latest == 1; got != tc.want {
				t.Errorf("single read probed the hand-over = %v, want %v", got, tc.want)
			}
			var dto struct {
				Handover *struct{} `json:"handover"`
			}
			if err := json.Unmarshal(one.Body.Bytes(), &dto); err != nil {
				t.Fatal(err)
			}
			if (dto.Handover != nil) != tc.want {
				t.Errorf("GET user handover present = %v, want %v", dto.Handover != nil, tc.want)
			}
			list := azServeApp(t, a, claims, http.MethodGet, "/api/v1/users?status=all", "")
			var page struct {
				Users []struct {
					Handover *struct{} `json:"handover"`
				} `json:"users"`
			}
			if err := json.Unmarshal(list.Body.Bytes(), &page); err != nil || len(page.Users) != 1 {
				t.Fatalf("list: %v %s", err, list.Body.String())
			}
			if (page.Users[0].Handover != nil) != tc.want {
				t.Errorf("list handover present = %v, want %v", page.Users[0].Handover != nil, tc.want)
			}
		})
	}
}

func TestListUsers_ImportIDMustBeAUUID(t *testing.T) {
	t.Parallel()
	a := statusListApp(t, membershiptest.NewFakeRepository(), &handoverProbe{})
	claims := azClaims(permission.IdentityPermissions.Users.View)
	rec := azServeApp(t, a, claims, http.MethodGet, "/api/v1/users?import_id=not-a-uuid", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("garbage import_id: %d %s", rec.Code, rec.Body.String())
	}
	var prob struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &prob); err != nil {
		t.Fatal(err)
	}
	if prob.Error != "invalid_filter" {
		t.Errorf("code = %q, want invalid_filter", prob.Error)
	}
	rec = azServeApp(t, a, claims, http.MethodGet, "/api/v1/users?import_id=0190a000-0000-7000-8000-0000000000aa", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("a UUID import_id: %d %s", rec.Code, rec.Body.String())
	}
}
