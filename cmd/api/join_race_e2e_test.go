//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(), the racers' too (they are
// joined before each round ends).
//
// arch-test:no-synctest — real concurrent HTTP against Postgres; no time-dependent logic of the
// test's own.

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
// concurrent POST /users of one person into two companies now rest on the person row lock (and,
// for a new address, the unique email). The test never asserts who wins, only what must hold
// whoever does:
//   - both joins answer 201 and name the same person: exactly one person row holds the address;
//   - no credential is clobbered: the person's credential was set exactly once in the round (by
//     the join that created them, or by the one initial password a join of the existing person
//     issued), and that join's password is the one that signs in. The other join found the
//     person Active in the first company and kept their login (person_existed, ADR 0079).
//
// The existing person has LEFT their home company: current nowhere (owner decision 2 of
// 2026-12-08: a switched-off membership elsewhere is current, and keeps the login for both joins).
func TestE2E_ConcurrentJoinsOfOnePersonIntoTwoCompanies(t *testing.T) {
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

				joined := map[int]ports.CreateUserResponse{}
				kept := 0
				for i, r := range res {
					if r.status != http.StatusCreated {
						t.Fatalf("round %d, join %d: %d %s, want 201", round, i, r.status, r.body)
					}
					joined[i] = decodeInto[ports.CreateUserResponse](t, r.body)
					if joined[i].PersonExisted {
						kept++
					}
				}
				if kept != 1 {
					t.Fatalf("round %d: %d joins kept the person's login, want exactly the second", round, kept)
				}
				if n := identitytest.CountPersonsWithEmail(t, f.Pool, addr); n != 1 {
					t.Fatalf("round %d: %d person rows hold %s, want exactly one", round, n, addr)
				}
				setter := credentialSetter(t, f, round, c.existing, joined)
				for i, pw := range passwords {
					r := f.postJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: addr, Password: pw, DeviceLabel: "e2e"})
					signsIn := r.status == http.StatusOK || errCodeOf(r) == ports.ErrCodeCompanyChoiceRequired
					if signsIn != (i == setter) {
						t.Fatalf("round %d: password of join %d signs in %v (%d %s), want only join %d's (the credential's setter)",
							round, i, signsIn, r.status, errCodeOf(r), setter)
					}
				}
			}
		})
	}
}

// credentialSetter is the join whose password the person's credential must be after a round: the
// one that created the person (person_existed false; the other kept that login), or, for a person
// who existed, the one join named by the round's only initial-password issue.
func credentialSetter(t *testing.T, f e2eFixture, round int, existing bool, joined map[int]ports.CreateUserResponse) int {
	t.Helper()
	personID := ""
	for i, j := range joined {
		if personID != "" && j.PersonID != personID {
			t.Fatalf("round %d: join %d made person %s, another made %s: two persons for one address", round, i, j.PersonID, personID)
		}
		personID = j.PersonID
	}
	issued := initialPasswordMemberships(t, f, personID)
	if !existing {
		if len(issued) != 0 {
			t.Fatalf("round %d: %d initial passwords issued to the person a join just created, want none", round, len(issued))
		}
		for i, j := range joined {
			if !j.PersonExisted {
				return i
			}
		}
		t.Fatalf("round %d: no join created the person", round)
	}
	if len(issued) != 1 {
		t.Fatalf("round %d: %d initial passwords issued to the person, want exactly one (none clobbered)", round, len(issued))
	}
	for i, j := range joined {
		if j.MembershipID == issued[0] {
			return i
		}
	}
	t.Fatalf("round %d: the initial password names membership %s, no join that succeeded", round, issued[0])
	return -1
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
