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
	all  []*membership.Membership
	byID map[membership.ID]*membership.Membership
}

func (p personMemberships) ListAllForPerson(context.Context, person.ID) ([]*membership.Membership, error) {
	return p.all, nil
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
	asked    [][]string
}

func (d *fixedDeactivators) ActiveMembershipsHoldingAny(_ context.Context, tid tenant.ID, perms []string) ([]membership.ID, error) {
	d.asked = append(d.asked, perms)
	return d.byTenant[tid], nil
}

func member(id string, tid tenant.ID, pid person.ID, s membership.Status, reportsTo membership.ID) *membership.Membership {
	return membership.UnmarshalFromDB(membership.Snapshot{ID: membership.ID(id), TenantID: tid, PersonID: pid, Status: s, ReportsTo: reportsTo})
}

// Owner decision 4 (2026-12-08): every company other than the one signed in to where the person is
// Active or Inactive (never Left) is told, through its identity.users.deactivate holders and the
// person's Active manager there; never the person themself; a switched-off manager is not told.
func TestSignedInElsewhere_TellsEachCompanyThatStillHasThePerson(t *testing.T) {
	t.Parallel()
	pid := person.ID(uuid.NewString())
	x, y, z, left := tenant.ID("t-x"), tenant.ID("t-y"), tenant.ID("t-z"), tenant.ID("t-left")
	inY := member("m-y", y, pid, membership.StatusActive, "boss-y")
	inZ := member("m-z", z, pid, membership.StatusInactive, "boss-z")
	bossY := member("boss-y", y, "other", membership.StatusActive, "")
	bossZ := member("boss-z", z, "other", membership.StatusInactive, "")
	ms := personMemberships{
		all: []*membership.Membership{
			member("m-x", x, pid, membership.StatusActive, ""), inY, inZ,
			member("m-left", left, pid, membership.StatusLeft, ""),
		},
		byID: map[membership.ID]*membership.Membership{"boss-y": bossY, "boss-z": bossZ},
	}
	holders := &fixedDeactivators{byTenant: map[tenant.ID][]membership.ID{
		y: {"admin-y", "boss-y", "m-y"}, z: {"admin-z"}, left: {"admin-left"}, x: {"admin-x"},
	}}
	b := SignedInElsewhere{Memberships: ms, Persons: namedPerson{"Asha", "Rao"}, Holders: holders}
	got, err := b.SignedInElsewhere(t.Context(), uuid.MustParse(pid.String()), x)
	if err != nil {
		t.Fatal(err)
	}
	want := notificationscommand.SignedInElsewhere{Name: "Asha Rao", Companies: []notificationscommand.ElsewhereCompany{
		{TenantID: y, MembershipID: "m-y", Tell: []membership.ID{"admin-y", "boss-y"}},
		{TenantID: z, MembershipID: "m-z", Tell: []membership.ID{"admin-z"}},
	}}
	if got.Name != want.Name || !slices.EqualFunc(got.Companies, want.Companies, func(a, b notificationscommand.ElsewhereCompany) bool {
		return a.TenantID == b.TenantID && a.MembershipID == b.MembershipID && slices.Equal(a.Tell, b.Tell)
	}) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for _, perms := range holders.asked {
		p := permission.IdentityPermissions
		if !slices.Equal(perms, []string{p.Users.Deactivate, p.Meta.TenantAdmin}) {
			t.Fatalf("asked for %v, want the deactivate holders", perms)
		}
	}
}

// A person current nowhere else costs one read and tells nobody.
func TestSignedInElsewhere_NowhereElseTellsNobody(t *testing.T) {
	t.Parallel()
	pid := person.ID(uuid.NewString())
	holders := &fixedDeactivators{}
	b := SignedInElsewhere{
		Memberships: personMemberships{all: []*membership.Membership{member("m-x", "t-x", pid, membership.StatusActive, "")}},
		Persons:     namedPerson{"Asha", "Rao"}, Holders: holders,
	}
	got, err := b.SignedInElsewhere(t.Context(), uuid.MustParse(pid.String()), "t-x")
	if err != nil || len(got.Companies) != 0 || len(holders.asked) != 0 {
		t.Fatalf("got %+v, %v; asked %v", got, err, holders.asked)
	}
}
