//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(), the racers' too (they are
// joined before each round ends).
//
// arch-test:no-synctest — real concurrent HTTP against Postgres; no time-dependent logic of the
// test's own.
// Safety layer: concurrent joins, raced over real HTTP against Postgres.

package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// joinRaceRounds is how many times each join race runs: the two requests must overlap in at
// least some rounds for the race to be tested.
const joinRaceRounds = 5

// Review T4-6 M6b. ADR 0079 dropped the unique index of one Active membership per person, so two
// concurrent POST /users of one person into two companies rest on the person row lock (and, for a
// new address, the unique email). Since the 2026-12-09 amendment a login is (company, email): each
// join gives its own membership a login holding the password its admin typed. The test never
// asserts who wins, only what must hold whoever does:
//   - both joins answer 201 and name the same person: exactly one person row holds the address;
//   - no credential is clobbered: each join issued exactly one initial password, to its own
//     membership, and each join's password signs in to its own company alone (to be changed).
//
// The existing person has LEFT their home company: current nowhere.
func TestSafety_ConcurrentJoinsOfOnePersonIntoTwoCompanies(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	a := f.registerAndLogin(t, "joina")
	b := f.registerAndLogin(t, "joinb")
	home := f.registerAndLogin(t, "joinhome")
	for _, c := range []struct {
		name     string
		existing bool
	}{{"a new address", false}, {"a person current nowhere", true}} {
		// arch-test:serial — the two races share the companies and their admins' attempt budgets; each
		// runs its rounds to completion first.
		t.Run(c.name, func(t *testing.T) {
			for round := range joinRaceRounds {
				addr := freshAddress("joiner")
				if c.existing {
					m := f.createMember(t, home, "joiner")
					f.wantStatus(t, "marked as left at home", f.authedJSON(t, http.MethodPost, "/api/v1/users/"+m.membershipID+"/departures",
						home.AccessToken, ports.MarkUserLeftRequest{Reason: "left before the race"}), http.StatusOK)
					addr = m.email
				}
				suffix := ids.NewV7().String()[24:]
				passwords := [2]string{"Join-A-Pass-2026!" + suffix, "Join-B-Pass-2026!" + suffix}
				res := f.raceJoins(t, addr, [2]string{a.AccessToken, b.AccessToken}, passwords)

				var joined [2]ports.CreateUserResponse
				for i, r := range res {
					if r.status != http.StatusCreated {
						t.Fatalf("round %d, join %d: %d %s, want 201", round, i, r.status, r.body)
					}
					joined[i] = decodeInto[ports.CreateUserResponse](t, r.body)
				}
				if joined[0].PersonID != joined[1].PersonID {
					t.Fatalf("round %d: the joins made persons %s and %s: two persons for one address", round, joined[0].PersonID, joined[1].PersonID)
				}
				if n := identitytest.CountPersonsWithEmail(t, f.Pool, addr); n != 1 {
					t.Fatalf("round %d: %d person rows hold %s, want exactly one", round, n, addr)
				}
				issued := initialPasswordMemberships(t, f, joined[0].PersonID)
				for i, j := range joined {
					if !slices.Contains(issued, j.MembershipID) {
						t.Fatalf("round %d: join %d's membership was issued no initial password (issued: %v)", round, i, issued)
					}
				}
				for i, pw := range passwords {
					got := f.rawLogin(t, addr, pw)
					if want := []string{a.TenantID, b.TenantID}[i]; tenantOfToken(t, got.AccessToken) != want || !got.MustChangePassword {
						t.Fatalf("round %d: join %d's password signed in to %s (must change %v), want its own company %s",
							round, i, tenantOfToken(t, got.AccessToken), got.MustChangePassword, want)
					}
				}
			}
		})
	}
}

// initialPasswordMemberships lists the membership of every identity.person_initial_password_issued.v1
// the outbox holds for the person.
func initialPasswordMemberships(t *testing.T, f e2eFixture, personID string) []string {
	t.Helper()
	var out []string
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, f.Pool) {
		if row.Message.Metadata.Get(messaging.HeaderEventType) != "identity.person_initial_password_issued.v1" {
			continue
		}
		var e struct {
			PersonID     string `json:"person_id"`
			MembershipID string `json:"membership_id"`
		}
		if err := json.Unmarshal(row.Message.Payload, &e); err != nil {
			t.Fatalf("decode the initial-password event: %v", err)
		}
		if e.PersonID == personID && !slices.Contains(out, e.MembershipID) {
			out = append(out, e.MembershipID)
		}
	}
	return out
}

// raceJoins fires POST /users of addr into two companies at the same instant, one with each
// admin token and password, and answers the two responses in that order.
func (f e2eFixture) raceJoins(t *testing.T, addr string, tokens, passwords [2]string) [2]httpResp {
	t.Helper()
	var res [2]httpResp
	var errs [2]error
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Go(func() {
			<-start
			res[i], errs[i] = f.tryDo(t.Context(), http.MethodPost, "/api/v1/users", tokens[i],
				ports.CreateUserRequest{Email: addr, Password: passwords[i], FirstName: "Joining", LastName: "Twice"}, nil)
		})
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("join %d: %v", i, err)
		}
	}
	return res
}
