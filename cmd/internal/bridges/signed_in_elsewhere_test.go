package bridges

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
)

type personMemberships struct {
	byID map[membership.ID]*membership.Membership
}

func (p personMemberships) GetByID(_ context.Context, tid tenant.ID, id membership.ID) (*membership.Membership, error) {
	if m, ok := p.byID[id]; ok && m.TenantID() == tid {
		return m, nil
	}
	return nil, membership.ErrNotFound
}

type namedPerson struct{ first, last string }

func (n namedPerson) GetByID(_ context.Context, id person.ID) (*person.Person, error) {
	return person.UnmarshalFromDB(person.Snapshot{ID: id, FirstName: n.first, LastName: n.last}), nil
}

type fixedDeactivators struct {
	byTenant map[tenant.ID][]membership.ID
	asked    []tenant.ID
	perms    [][]string
}

func (d *fixedDeactivators) ActiveMembershipsHoldingAny(_ context.Context, tid tenant.ID, perms []string) ([]membership.ID, error) {
	d.asked = append(d.asked, tid)
	d.perms = append(d.perms, perms)
	return d.byTenant[tid], nil
}

func member(id string, tid tenant.ID, pid person.ID, s membership.Status, reportsTo membership.ID) *membership.Membership {
	return membership.UnmarshalFromDB(membership.Snapshot{ID: membership.ID(id), TenantID: tid, PersonID: pid, Status: s, ReportsTo: reportsTo})
}

// One device per login (ADR 0079 amendment fix round 1, I1): only the company of the login that
// signed in is told, through its deactivate holders and the member's Active manager there; never
// the member themself; no other company is read.
func TestSignedInElsewhere_TellsOnlyTheLoginsCompany(t *testing.T) {
	t.Parallel()
	pid := person.ID(uuid.NewString())
	x, y := tenant.ID("t-x"), tenant.ID("t-y")
	ms := personMemberships{byID: map[membership.ID]*membership.Membership{
		"m-x":    member("m-x", x, pid, membership.StatusActive, "boss-x"),
		"boss-x": member("boss-x", x, "other", membership.StatusActive, ""),
		"m-y":    member("m-y", y, pid, membership.StatusActive, ""),
	}}
	holders := &fixedDeactivators{byTenant: map[tenant.ID][]membership.ID{x: {"admin-x", "boss-x", "m-x"}, y: {"admin-y"}}}
	b := SignedInElsewhere{Memberships: ms, Persons: namedPerson{"Asha", "Rao"}, Holders: holders}
	got, err := b.SignedInElsewhere(t.Context(), uuid.MustParse(pid.String()), x, "m-x")
	if err != nil {
		t.Fatal(err)
	}
	want := notificationscommand.SignedInElsewhere{Name: "Asha Rao", Tell: []membership.ID{"admin-x", "boss-x"}}
	if got.Name != want.Name || !slices.Equal(got.Tell, want.Tell) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if !slices.Equal(holders.asked, []tenant.ID{x}) {
		t.Fatalf("asked companies %v, want only the login's own", holders.asked)
	}
	p := permission.IdentityPermissions
	if !slices.Equal(holders.perms[0], []string{p.Users.Deactivate, p.Meta.TenantAdmin}) {
		t.Fatalf("asked for %v, want the deactivate holders", holders.perms[0])
	}
}

// A member who is no longer current (Left), gone, or someone else's membership tells nobody; a
// switched-off manager is not told.
func TestSignedInElsewhere_NotCurrentTellsNobody(t *testing.T) {
	t.Parallel()
	pid := person.ID(uuid.NewString())
	x := tenant.ID("t-x")
	ms := personMemberships{byID: map[membership.ID]*membership.Membership{
		"m-left":   member("m-left", x, pid, membership.StatusLeft, ""),
		"m-other":  member("m-other", x, "someone-else", membership.StatusActive, ""),
		"m-off":    member("m-off", x, pid, membership.StatusInactive, "boss-off"),
		"boss-off": member("boss-off", x, "other", membership.StatusInactive, ""),
	}}
	holders := &fixedDeactivators{}
	b := SignedInElsewhere{Memberships: ms, Persons: namedPerson{"Asha", "Rao"}, Holders: holders}
	for _, id := range []membership.ID{"m-left", "m-other", "m-gone", "m-off"} {
		got, err := b.SignedInElsewhere(t.Context(), uuid.MustParse(pid.String()), x, id)
		if err != nil || len(got.Tell) != 0 {
			t.Fatalf("%s: got %+v, %v; want nobody told", id, got, err)
		}
	}
}
