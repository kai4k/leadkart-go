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

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// joinRaceRounds is how many times each join race runs: the two requests must overlap in at
// least some rounds for the race to be tested.
const joinRaceRounds = 5

// Review T4-6 M6b. ADR 0079 dropped the unique index of one Active membership per person, so two
// concurrent POST /users of one person into two companies now rest on the person row lock (and,
// for a new address, the unique email). The test never asserts who wins, only what must hold
// whoever does:
//   - every answer is 201 or 409 email_has_active_membership, at least one is 201, and every
//     201 names the same person: exactly one person row holds the address;
//   - no credential is clobbered: the person's credential was set exactly once in the round (by
//     the join that created them, or by the one initial password a join of the existing person
//     issued), and that join's password is the one that signs in.
//
// Both joins may succeed once a join keeps the credential of a person Active elsewhere (Task 7);
// the invariants hold either way.
func TestE2E_ConcurrentJoinsOfOnePersonIntoTwoCompanies(t *testing.T) {
	f := newE2EFixture(t)
	a := f.registerAndLogin(t, "joina")
	b := f.registerAndLogin(t, "joinb")
	home := f.registerAndLogin(t, "joinhome")
	for _, c := range []struct {
		name     string
		existing bool
	}{{"a new address", false}, {"a person active nowhere", true}} {
		t.Run(c.name, func(t *testing.T) {
			for round := range joinRaceRounds {
				addr := freshAddress("joiner")
				if c.existing {
					m := f.createMember(t, home, "joiner")
					f.wantStatus(t, "switch off at home", f.switchOff(t, home.AccessToken, m.membershipID), http.StatusOK)
					addr = m.email
				}
				suffix := ids.NewV7().String()[24:]
				passwords := [2]string{"Join-A-Pass-2026!" + suffix, "Join-B-Pass-2026!" + suffix}
				res := f.raceJoins(t, addr, [2]string{a.AccessToken, b.AccessToken}, passwords)

				joined := map[int]ports.CreateUserResponse{}
				for i, r := range res {
					switch {
					case r.status == http.StatusCreated:
						joined[i] = decodeInto[ports.CreateUserResponse](t, r.body)
					case r.status != http.StatusConflict || errCodeOf(r) != ports.ErrCodeEmailHasActiveMembership:
						t.Fatalf("round %d, join %d: %d %s, want 201 or 409 email_has_active_membership", round, i, r.status, r.body)
					}
				}
				if len(joined) == 0 {
					t.Fatalf("round %d: neither join succeeded", round)
				}
				if n := f.personRows(t, addr); n != 1 {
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
// one that created the person (person_existed false; no join may issue another), or, for a person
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

// personRows counts the person rows holding addr.
func (f e2eFixture) personRows(t *testing.T, addr string) int {
	t.Helper()
	var n int
	f.asPlatform(t, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT count(*) FROM identity.persons WHERE lower(email) = lower($1)`, addr).Scan(&n)
	})
	return n
}
