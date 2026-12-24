//go:build integration

// Identity fix round 2, M9: the member picker offers only people who can be
// assigned a lead. The SQL filters (active person, not globally
// suspended, active membership, this tenant) were pinned only by end-to-end
// tests that plain `go test ./...` never runs.
// arch-test:no-timeout-needed — each test is a handful of single-statement queries
// on t.Context() (bounded by the test run's own deadline).

package adapters_test

import (
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// TestMemberSearch shares one database between its cases, which run one at a time and seed what they read.
func TestMemberSearch(t *testing.T) {
	t.Parallel()
	repoFixture(t)                                                 // holds the database from the first case to the last
	t.Run("OffersOnlyPeopleWhoCanBeAssigned", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		tx := pg.NewTransactor(pool)
		persons, members := adapters.NewPersonRepository(pool, tx), adapters.NewMembershipRepository(pool, tx)
		tenants := adapters.NewTenantRepository(pool, tx)
		search := adapters.NewMemberSearchPG(pool, tx)
		tnA, tnB := seedTenant(t, tenants), seedTenant(t, tenants)
		marker := "Zq" + ids.NewV7().String()[24:32] // unique to this test; letters and digits only

		// seed adds a person named "<marker> <last>" with an ACTIVE membership of tn.
		seed := func(tn tenancy.ID, last string, mutate func(*person.Snapshot)) memberid.ID {
			t.Helper()
			addr, err := email.New("ms-" + ids.NewV7().String() + "@example.test")
			if err != nil {
				t.Fatal(err)
			}
			base := newPerson(t, addr.String())
			snap := person.Snapshot{
				ID: base.ID(), Email: base.Email(), FirstName: marker, LastName: last, IsActive: true, CreatedAt: testNow,
			}
			if mutate != nil {
				mutate(&snap)
			}
			p := person.UnmarshalFromDB(snap)
			if err := persons.Add(t.Context(), p); err != nil {
				t.Fatalf("persons.Add: %v", err)
			}
			m, err := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tn, memberid.ID(""), testNow)
			if err != nil {
				t.Fatal(err)
			}
			if err := members.Add(tenancy.WithID(t.Context(), tenancy.ID(tn.String())), m); err != nil {
				t.Fatalf("members.Add: %v", err)
			}
			return m.ID()
		}

		want := seed(tnA.ID(), "Active", nil)
		seed(tnA.ID(), "Inactive", func(s *person.Snapshot) { s.IsActive = false })
		seed(tnA.ID(), "Suspended", func(s *person.Snapshot) {
			s.IsGloballySuspended = true
			s.GloballySuspendedAt = testNow
			s.GlobalSuspensionReason = "abuse"
		})
		seed(tnB.ID(), "OtherTenant", nil)

		ctx := tenancy.WithID(t.Context(), tenancy.ID(tnA.ID().String()))
		hits, err := search.SearchCurrentMembers(ctx, tnA.ID(), marker, 20, query.Anyone())
		if err != nil {
			t.Fatalf("SearchCurrentMembers: %v", err)
		}
		got := make([]string, 0, len(hits))
		for _, h := range hits {
			got = append(got, h.DisplayName)
		}
		if len(hits) != 1 || hits[0].MembershipID != want.String() {
			t.Fatalf("hits = %v, want only the active person of this tenant (%s)", got, want)
		}

		// The tenant B search sees only its own member, never tenant A's.
		ctxB := tenancy.WithID(t.Context(), tenancy.ID(tnB.ID().String()))
		hitsB, err := search.SearchCurrentMembers(ctxB, tnB.ID(), marker, 20, query.Anyone())
		if err != nil {
			t.Fatal(err)
		}
		if len(hitsB) != 1 || !slices.Equal([]string{hitsB[0].DisplayName}, []string{marker + " OtherTenant"}) {
			t.Fatalf("tenant B hits = %v, want only its own member", hitsB)
		}
	})
	// A typed % or _ matches itself, not "anything".
	t.Run("WildcardsMatchThemselves", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		tx := pg.NewTransactor(pool)
		persons, members := adapters.NewPersonRepository(pool, tx), adapters.NewMembershipRepository(pool, tx)
		tn := seedTenant(t, adapters.NewTenantRepository(pool, tx))
		search := adapters.NewMemberSearchPG(pool, tx)
		marker := "Wq" + ids.NewV7().String()[24:32]
		for _, last := range []string{"plain", "50%off", "a_b"} {
			p := seedPerson(t, persons, "wild-"+ids.NewV7().String()+"@example.test")
			if err := persons.UpdateByID(t.Context(), p.ID(), func(x *person.Person) (bool, error) {
				return true, x.UpdateProfile(marker, last, testNow)
			}); err != nil {
				t.Fatalf("UpdateProfile: %v", err)
			}
			m, err := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tn.ID(), memberid.ID(""), testNow)
			if err != nil {
				t.Fatal(err)
			}
			if err := members.Add(tenancy.WithID(t.Context(), tenancy.ID(tn.ID().String())), m); err != nil {
				t.Fatal(err)
			}
		}
		ctx := tenancy.WithID(t.Context(), tenancy.ID(tn.ID().String()))
		for q, want := range map[string]int{marker + " 50%": 1, marker + " a_": 1, marker + " ": 3, "%" + marker[:3] + "%": 0} {
			hits, err := search.SearchCurrentMembers(ctx, tn.ID(), q, 20, query.Anyone())
			if err != nil {
				t.Fatal(err)
			}
			if len(hits) != want {
				t.Errorf("query %q: %d hits, want %d", q, len(hits), want)
			}
		}
	})
	// A switched-off member is still with the company, so the picker finds them (flagged "inactive");
	// a member who left is never offered.
	t.Run("FindsInactiveNeverLeft", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		tx := pg.NewTransactor(pool)
		persons, members := adapters.NewPersonRepository(pool, tx), adapters.NewMembershipRepository(pool, tx)
		tn := seedTenant(t, adapters.NewTenantRepository(pool, tx))
		search := adapters.NewMemberSearchPG(pool, tx)
		marker := "Yq" + ids.NewV7().String()[24:32]
		ctx := tenancy.WithID(t.Context(), tenancy.ID(tn.ID().String()))
		seed := func(last string, move func(*membership.Membership) error) memberid.ID {
			t.Helper()
			p := seedPerson(t, persons, "ss-"+ids.NewV7().String()+"@example.test")
			if err := persons.UpdateByID(t.Context(), p.ID(), func(x *person.Person) (bool, error) {
				return true, x.UpdateProfile(marker, last, testNow)
			}); err != nil {
				t.Fatalf("UpdateProfile: %v", err)
			}
			m, err := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tn.ID(), memberid.ID(""), testNow)
			if err != nil {
				t.Fatal(err)
			}
			if move != nil {
				if err := move(m); err != nil {
					t.Fatal(err)
				}
			}
			if err := members.Add(ctx, m); err != nil {
				t.Fatal(err)
			}
			return m.ID()
		}
		live := seed("Live", nil)
		off := seed("Off", func(m *membership.Membership) error { return m.SwitchOff("away", testNow) })
		seed("Gone", func(m *membership.Membership) error { return m.MarkLeft("left", membership.HandoverPlan{}, testNow) })

		hits, err := search.SearchCurrentMembers(ctx, tn.ID(), marker, 20, query.Anyone())
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, h := range hits {
			got[h.MembershipID] = h.Status
		}
		if len(got) != 2 || got[live.String()] != "active" || got[off.String()] != "inactive" {
			t.Fatalf("hits = %v, want the active and the inactive member only, each with its status", got)
		}
	})
}
