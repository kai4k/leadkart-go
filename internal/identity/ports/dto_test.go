//go:build integration

package ports_test

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	tsdb "github.com/leadkart/leadkart-go/internal/common/testsupport/db"
	stddb "github.com/leadkart/leadkart-go/internal/common/testsupport/stddb"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// arch-test:no-timeout-needed — every request carries t.Context(), the racers' too (they are
// joined before each round ends).
//
// arch-test:no-synctest — real concurrent HTTP against Postgres; no time-dependent logic of the
// test's own.
// Safety layer: concurrent joins, raced over real HTTP against Postgres.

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
	f := hosttest.NewHTTPFixture(t)
	a := f.RegisterAndLogin(t, "joina")
	b := f.RegisterAndLogin(t, "joinb")
	home := f.RegisterAndLogin(t, "joinhome")
	for _, c := range []struct {
		name     string
		existing bool
	}{{"a new address", false}, {"a person current nowhere", true}} {
		// arch-test:serial — the two races share the companies and their admins' attempt budgets; each
		// runs its rounds to completion first.
		t.Run(c.name, func(t *testing.T) {
			for round := range joinRaceRounds {
				addr := hosttest.FreshAddress("joiner")
				if c.existing {
					m := f.CreateMember(t, home, "joiner")
					f.WantStatus(t, "marked as left at home", f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+m.MembershipID+"/departures",
						home.AccessToken, ports.MarkUserLeftRequest{Reason: "left before the race"}), http.StatusOK)
					addr = m.Email
				}
				suffix := ids.NewV7().String()[24:]
				passwords := [2]string{"Join-A-Pass-2026!" + suffix, "Join-B-Pass-2026!" + suffix}
				res := f.RaceJoins(t, addr, [2]string{a.AccessToken, b.AccessToken}, passwords)

				var joined [2]ports.CreateUserResponse
				for i, r := range res {
					if r.Status != http.StatusCreated {
						t.Fatalf("round %d, join %d: %d %s, want 201", round, i, r.Status, r.Body)
					}
					joined[i] = hosttest.DecodeInto[ports.CreateUserResponse](t, r.Body)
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
					got := f.RawLogin(t, addr, pw)
					if want := []string{a.TenantID, b.TenantID}[i]; hosttest.TenantOfToken(t, got.AccessToken) != want || !got.MustChangePassword {
						t.Fatalf("round %d: join %d's password signed in to %s (must change %v), want its own company %s",
							round, i, hosttest.TenantOfToken(t, got.AccessToken), got.MustChangePassword, want)
					}
				}
			}
		})
	}
}

// initialPasswordMemberships lists the membership of every identity.person_initial_password_issued.v1
// the outbox holds for the person.
func initialPasswordMemberships(t *testing.T, f hosttest.HTTPFixture, personID string) []string {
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

// arch-test:no-timeout-needed — newHTTPChainFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context(); the lock waits are bounded
// by the deadlock detector (1 s) and an explicit 10 s deadline.
//

// Review F7 fix wave 1, N1: every login-row lock of a session transaction is taken in membership order, so a
// stranger's registration, which locks the logins in that order, never deadlocks with a session. Each test
// below plays the registration on one path of the session: it holds the lower login's row, waits until the
// session queues on a row lock, then asks for the higher login's row. A session holding the higher row (or
// reading it first) while it waits for the lower crosses the registration, and Postgres answers 40P01 to one of
// them; with the order fixed the session queues holding no login row and both finish.
//
// crossingRegistration runs session while a registration of lo then hi crosses it, and answers its response.
func crossingRegistration(t *testing.T, f hosttest.HTTPFixture, lo, hi string, session func() hosttest.HttpResp) hosttest.HttpResp {
	t.Helper()
	ctx := t.Context()
	deadlocks := func() int {
		t.Helper()
		n, err := tsdb.New(f.Pool).DatabaseDeadlocks(ctx)
		if err != nil || n == nil {
			t.Fatalf("read the deadlock count: %v", err)
		}
		return int(*n)
	}
	before := deadlocks()
	tx, err := f.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op
	rlstest.SetSessionPlatformLocal(t, ctx, tx)
	lockLogin := func(id string) error { _, err := stddb.New(tx).HoldMembershipLoginLock(ctx, id); return err }
	if err := lockLogin(lo); err != nil {
		t.Fatalf("the registration's first row (the lower login): %v", err)
	}
	backend, err := stddb.New(tx).BackendPid(ctx)
	if err != nil {
		t.Fatal(err)
	}

	answered := make(chan hosttest.HttpResp, 1)
	go func() { answered <- session() }()

	// arch-test:wait-justified — bounded poll (10 s) for the session to queue on the row lock; no event to wait on
	deadline := time.Now().Add(10 * time.Second)
	for {
		queued, err := tsdb.New(f.Pool).CountMembershipLoginLockWaiters(ctx, backend)
		if err != nil {
			t.Fatal(err)
		}
		if queued > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the session never queued on the held login row")
		}
		time.Sleep(10 * time.Millisecond) // arch-test:wait-justified — poll interval inside the deadline-bounded loop
	}
	// The registration's second row.
	if err := lockLogin(hi); err != nil {
		if pg.IsDeadlock(err) {
			t.Fatalf("the registration deadlocked with the session (40P01): %v", err)
		}
		t.Fatalf("the registration's second row (the higher login): %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got := <-answered
	if n := deadlocks() - before; n != 0 {
		t.Fatalf("Postgres detected %d deadlock(s) (40P01) between the session and the registration; the session answered %d", n, got.Status)
	}
	return got
}

// One-step sign-in: MIXED when the person holds two logins with different passwords and the browser is trusted
// on one only (its right password counts on the browser's rows; the other login counts on its own).
func TestSafety_KnownBrowser_AMixedSessionLocksLoginsInMembershipOrder(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixture(t, nil)
	a := f.RegisterAndLogin(t, "lockorda")
	b := f.RegisterAndLogin(t, "lockordb")
	m := f.CreateMember(t, a, "lockord")
	const passwordB = "Other-Company-Pass-2026!"
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", b.AccessToken,
		ports.CreateUserRequest{Email: m.Email, Password: passwordB, FirstName: "Lock", LastName: "Order"})
	f.WantStatus(t, "B adds the same person with a password of its own", r, http.StatusCreated)
	membershipB := hosttest.DecodeInto[ports.CreateUserResponse](t, r.Body).MembershipID
	identitytest.ClearMustChangePassword(t, f.Pool, m.Email)
	identitytest.SettlePassword(t, f.Pool, m.Email)

	lo, hi, loPassword := m.MembershipID, membershipB, m.Password
	if hi < lo {
		lo, hi, loPassword = hi, lo, passwordB
	}
	signIn := func(token, forwarded string) hosttest.HttpResp {
		h := map[string]string{"X-Forwarded-For": forwarded}
		if token != "" {
			h[ports.DeviceTokenHeader] = token
		}
		resp, err := f.TryDo(t.Context(), http.MethodPost, "/api/v1/auth/login", "",
			ports.LoginRequest{Email: m.Email, Password: loPassword, DeviceLabel: "lock-order"}, h)
		if err != nil {
			return hosttest.HttpResp{Status: -1, Body: []byte(err.Error())}
		}
		return resp
	}
	first := signIn("", "198.51.100.81")
	f.WantStatus(t, "the first sign-in with the lower login's password", first, http.StatusOK)
	var opened ports.LoginResponse
	if err := json.Unmarshal(first.Body, &opened); err != nil || opened.DeviceToken == "" {
		t.Fatalf("the first sign-in answered no device_token: %v", err)
	}
	got := crossingRegistration(t, f, lo, hi, func() hosttest.HttpResp { return signIn(opened.DeviceToken, "198.51.100.82") })
	f.WantStatus(t, "the known browser's mixed sign-in once the registration is done", got, http.StatusOK)
}

// The second step of a challenge that offered two companies, with the browser trusted on the lower login only:
// the success clear writes the higher login's own row, the re-proof reads both in company-name order.
func TestSafety_KnownBrowser_AMixedSecondStepLocksLoginsInMembershipOrder(t *testing.T) {
	t.Parallel()
	f, w := hosttest.MfaFixture(t, config.StaffMfaOptional)
	two := f.ActiveInTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, two.Person.Email)
	identitytest.SettlePassword(t, f.Pool, two.Person.Email)
	secret := hosttest.SeedFactor(t, w, two.Person.PersonID)
	addr, err := email.New(two.Person.Email)
	if err != nil {
		t.Fatal(err)
	}
	lo, hi := two.Person.MembershipID, two.MembershipB
	if hi < lo {
		lo, hi = hi, lo
	}

	// A first full sign-in (password, second step, company choice) trusts the browser on both logins.
	step := f.PostJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{
		MfaToken: f.MfaChallenge(t, two.Person.Email, two.Person.Password, ports.ErrCodeMfaRequired), Code: hosttest.TotpAt(t, secret, time.Now()),
	})
	if step.Status != http.StatusForbidden || hosttest.ErrCodeOf(step) != ports.ErrCodeCompanyChoiceRequired {
		t.Fatalf("the first second step = %d %s, want 403 company_choice_required", step.Status, step.Body)
	}
	chosen := f.PostJSON(t, "/api/v1/auth/login/company", ports.CompanyChoiceRequest{
		CompanyChoiceToken: hosttest.DecodeInto[ports.CompanyChoiceRequiredProblem](t, step.Body).CompanyChoiceToken, MembershipID: two.Person.MembershipID,
	})
	f.WantStatus(t, "the first company choice", chosen, http.StatusOK)
	token := hosttest.DecodeInto[ports.LoginResponse](t, chosen.Body).DeviceToken
	if token == "" {
		t.Fatal("the first sign-in answered no device_token")
	}
	if _, ok := w.Issuer.VerifyDeviceToken(addr, token); !ok {
		t.Fatal("the answered device_token does not verify")
	}
	dropTrust(t, f, hi) // the browser stays trusted on the lower login only

	r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/auth/login", "",
		ports.LoginRequest{Email: two.Person.Email, Password: two.Person.Password, DeviceLabel: "http"}, map[string]string{ports.DeviceTokenHeader: token})
	if r.Status != http.StatusForbidden || hosttest.ErrCodeOf(r) != ports.ErrCodeMfaRequired {
		t.Fatalf("the known browser's password step = %d %s, want 403 mfa_required", r.Status, r.Body)
	}
	bound := hosttest.DecodeInto[ports.MfaChallengeProblem](t, r.Body).MfaToken
	code := hosttest.TotpAt(t, secret, time.Now().Add(30*time.Second))
	got := crossingRegistration(t, f, lo, hi, func() hosttest.HttpResp {
		resp, err := f.TryDo(t.Context(), http.MethodPost, "/api/v1/auth/login/mfa", "",
			ports.MfaCodeRequest{MfaToken: bound, Code: code}, map[string]string{ports.DeviceTokenHeader: token})
		if err != nil {
			return hosttest.HttpResp{Status: -1, Body: []byte(err.Error())}
		}
		return resp
	})
	if got.Status != http.StatusForbidden || hosttest.ErrCodeOf(got) != ports.ErrCodeCompanyChoiceRequired {
		t.Fatalf("the second step = %d %s, want 403 company_choice_required once the registration is done", got.Status, got.Body)
	}
}

// The company choice: the target's re-read, then the offered logins in company-name order. The company named
// first is the higher login here (it joined the person later), and it is the one chosen.
func TestSafety_CompanyChoice_LocksLoginsInMembershipOrder(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixture(t, nil)
	two := f.ActiveInTwo(t)
	identitytest.ClearMustChangePassword(t, f.Pool, two.Person.Email)
	identitytest.SettlePassword(t, f.Pool, two.Person.Email)
	lo, hi := two.Person.MembershipID, two.MembershipB
	if hi < lo {
		t.Fatalf("company B's login %s is below A's %s: the test needs the company named first (alpha, B) to be the higher login", hi, lo)
	}
	choice := f.ChoiceRequired(t, two)
	got := crossingRegistration(t, f, lo, hi, func() hosttest.HttpResp {
		resp, err := f.TryDo(t.Context(), http.MethodPost, "/api/v1/auth/login/company", "",
			ports.CompanyChoiceRequest{CompanyChoiceToken: choice.CompanyChoiceToken, MembershipID: hi}, nil)
		if err != nil {
			return hosttest.HttpResp{Status: -1, Body: []byte(err.Error())}
		}
		return resp
	})
	f.WantStatus(t, "the company choice once the registration is done", got, http.StatusOK)
}

// dropTrust deletes every browser's trust row of the login.
func dropTrust(t *testing.T, f hosttest.HTTPFixture, membershipID string) {
	t.Helper()
	tx, err := f.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context()) //nolint:errcheck // rollback after commit is a no-op
	rlstest.SetSessionPlatformLocal(t, t.Context(), tx)
	rows, err := stddb.New(tx).DeleteLoginDeviceTrustOfMember(t.Context(), membershipID)
	if err != nil || rows == 0 {
		t.Fatalf("drop the trust on %s: %v, rows %d", membershipID, err, rows)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).
// ADR 0069 H6: the last active owner of a tenant cannot be removed, however
// the removal is attempted and however many removals race. The per-tenant
// authority lock makes the check and the write one step; the person-level
// routes guard every tenant the person actively belongs to.
// Safety layer: the authority lock under concurrent removals, not a journey.

// TestSafety_AuthorityLock_OwnersRemovingEachOtherLeaveOne: two owners remove each
// other at the same moment (deactivate, then revoke the Company Owner role),
// many times. Exactly one removal wins and the tenant always keeps an owner.
func TestSafety_AuthorityLock_OwnersRemovingEachOtherLeaveOne(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	first := f.RegisterAndLogin(t, "race")
	second := f.AddSecondOwner(t, first, "owner-b")
	ownerRole := f.RoleIDByName(t, first.AccessToken, role.SystemRoles.Tenant.CompanyOwner)
	adminM := f.CreateMember(t, first, "observer")
	f.AssignRole(t, first.AccessToken, adminM.MembershipID, f.RoleIDByName(t, first.AccessToken, role.SystemRoles.Tenant.Administrator))
	observer := f.LoginToken(t, adminM.Email, adminM.Password)
	// The owners' sessions: an owner put back by a reactivation signs in again with the temporary
	// password it was given (RR2-C1), so the next round fires with that session.
	owners := [2]struct{ tok, personID, email string }{
		{first.AccessToken, first.PersonID, first.Email},
		{f.LoginToken(t, second.Email, second.Password), second.PersonID, second.Email},
	}

	const rounds = 12
	type result struct{ status int }
	race := func(t *testing.T, name string, fire func(tok, targetID string) hosttest.HttpResp, restore func(winner, loser int, loserID string)) {
		for i := range rounds {
			var wg sync.WaitGroup
			var res [2]result
			start := make(chan struct{})
			actors := [2]struct{ tok, self, other string }{
				{owners[0].tok, first.MembershipID, second.MembershipID},
				{owners[1].tok, second.MembershipID, first.MembershipID},
			}
			for k := range actors {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					res[k] = result{fire(actors[k].tok, actors[k].other).Status}
				}()
			}
			close(start)
			wg.Wait()
			wins := 0
			for _, r := range res {
				if r.status == http.StatusOK {
					wins++
				}
			}
			if wins > 1 {
				t.Fatalf("%s round %d: both removals succeeded (%d, %d): the tenant has no owner left", name, i, res[0].status, res[1].status)
			}
			if got := f.ActiveOwners(t, observer, ownerRole); got < 1 {
				t.Fatalf("%s round %d: %d active owners left (statuses %d, %d)", name, i, got, res[0].status, res[1].status)
			}
			// Whoever's request returned 204 removed the OTHER owner, so that
			// requester is the survivor and puts the loser back for the next round.
			switch {
			case res[0].status == http.StatusOK:
				restore(0, 1, actors[1].self)
			case res[1].status == http.StatusOK:
				restore(1, 0, actors[0].self)
			}
		}
	}

	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("deactivate", func(t *testing.T) {
		race(t, "deactivate",
			func(tok, targetID string) hosttest.HttpResp {
				return f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+targetID+"/departures", tok, ports.MarkUserLeftRequest{Reason: "owner race"})
			},
			func(_, loser int, loserID string) {
				// An owner's reactivation is LeadKart staff's (RR2-C1).
				temp := f.StaffReactivate(t, first.TenantID, loserID)
				owners[loser].tok = f.SignInAfterReactivation(t, owners[loser].personID, owners[loser].email, temp)
			})
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("revoke the Company Owner role", func(t *testing.T) {
		race(t, "revoke",
			func(tok, targetID string) hosttest.HttpResp {
				return f.AuthedJSON(t, http.MethodDelete, "/api/v1/users/"+targetID+"/roles/"+ownerRole, tok, nil)
			},
			func(winner, _ int, loserID string) {
				f.AssignRole(t, owners[winner].tok, loserID, ownerRole)
			})
	})
}

// TestSafety_PersonLevel_LastOwnerCannotBeSuspended: the operator
// routes that take a person out of every tenant at once refuse (409
// last_owner_protected, nothing changed) when the person is a tenant's only
// active owner, and work once another active owner exists.
func TestSafety_PersonLevel_LastOwnerCannotBeSuspended(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	op := f.MintPlatformTokenWith(t, nil, false)
	v := f.RegisterAndLogin(t, "plast")

	// arch-test:serial — subtests share one fixture and one tenant.
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("global suspend", func(t *testing.T) {
		r := f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/persons/"+v.PersonID+"/global-suspend", op, ports.GlobalSuspendPersonRequest{Reason: "owner guard test"})
		f.WantForbidden(t, "suspend the only owner", r, http.StatusConflict, "last_owner_protected")
		if g := f.AuthedJSON(t, http.MethodGet, "/api/v1/platform/persons/"+v.PersonID, op, nil); g.Status != http.StatusOK || bytesContains(g.Body, `"is_globally_suspended":true`) {
			t.Errorf("person after a refused suspend: %d %s", g.Status, g.Body)
		}
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("a second active owner lifts the guard", func(t *testing.T) {
		f.AddSecondOwner(t, v, "owner-b")
		if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/persons/"+v.PersonID+"/global-suspend", op, ports.GlobalSuspendPersonRequest{Reason: "owner guard test"}); r.Status != http.StatusOK {
			t.Fatalf("suspend with a second owner: %d %s", r.Status, r.Body)
		}
	})
}

func bytesContains(b []byte, sub string) bool { return strings.Contains(string(b), sub) }

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).
//
// arch-test:no-synctest — the races cross the real pgx pool and Postgres row
// locks; a virtual clock cannot order them.
// ADR 0069 / hierarchy round 4, I1: every writer of a membership serialises on
// the membership row. A profile transaction that loaded a member before an
// authority change committed must not write that stale snapshot back over the
// change. Each test interleaves one slow profile transaction (holding a stale
// load) with a real authority command over HTTP, both really committing.
// Safety layer: the membership row lock and the last-owner guard, ordered by real transactions over HTTP.

const staleProfileMessage = "profile edited under a stale load"

// The statements the competing commands queue on, as pg_stat_activity shows them
// (the sqlc query name is part of the statement text).
const (
	membershipRowLoad = "%GetMembershipByIDForUpdate%"
	personRowLoad     = "%GetPersonByIDForUpdate%"
	loginRowLoad      = "%GetMembershipLoginForUpdate%"
)

// lockHolder is a transaction that holds a row lock under test while it keeps a
// stale load, until the test releases it.
type lockHolder struct {
	pid     uint32 // the holder transaction's backend pid
	release chan struct{}
	done    chan struct{} // closed once the holder has committed (or failed) and returned
}

// holdRowLock runs run on its own goroutine. run calls hold(ctx) right after its
// transaction (the one in ctx) took the row lock under test; hold reports that
// transaction's pid and blocks until the test releases it. holdRowLock returns
// once hold was reached.
func holdRowLock(t *testing.T, what string, run func(hold func(ctx context.Context) error) error) lockHolder {
	t.Helper()
	h := lockHolder{release: make(chan struct{}), done: make(chan struct{})}
	pids := make(chan uint32, 1)
	go func() {
		defer close(h.done)
		err := run(func(ctx context.Context) error {
			tx, ok := pg.TxFromContext(ctx)
			if !ok {
				return errors.New("no transaction in the context: the holder's pid is unknown")
			}
			pids <- tx.Conn().PgConn().PID()
			// A test that dies before it releases the holder cancels ctx (t.Context()), so the
			// holder rolls back and gives its connection back instead of hanging the pool's cleanup.
			select {
			case <-h.release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		if err != nil && t.Context().Err() == nil { // an ended test already reported why
			t.Errorf("%s: %v", what, err)
		}
	}()
	select {
	case h.pid = <-pids:
	case <-h.done:
		t.Fatalf("%s returned before it held the row lock", what)
	}
	return h
}

// requireQueued proves the competing request queued behind the holder on a
// statement matching queryLike (instead of going through while the holder keeps
// its stale load), then releases the holder and waits for both, whatever the
// verdict, so nothing outlives the test.
func (h lockHolder) requireQueued(t *testing.T, f hosttest.HTTPFixture, queryLike string, requestDone <-chan struct{}) {
	t.Helper()
	dsn, ok := hosttest.OwnerDSNs.Load(f.Pool)
	err := errors.New("no owner DSN for this fixture")
	if ok {
		err = pgtest.RequireQueued(t.Context(), dsn.(string), queryLike, h.pid, requestDone)
	}
	close(h.release)
	<-h.done
	<-requestDone
	if err != nil {
		t.Fatalf("the competing request must queue behind the held row lock: %v", err)
	}
}

// slowProfileUpdate starts a profile update through the membership repository
// that holds the member's row lock with its loaded snapshot until released, then
// writes that (by then stale) snapshot and commits. Its transaction is the
// ambient one, so the test knows its pid; the repository joins it.
func slowProfileUpdate(t *testing.T, f hosttest.HTTPFixture, tenantID, membershipID string) lockHolder {
	t.Helper()
	tx := pg.NewTransactor(f.Pool)
	repo := adapters.NewMembershipRepository(f.Pool, tx)
	return holdRowLock(t, "slow profile update", func(hold func(context.Context) error) error {
		return tx.WithinTenantTx(t.Context(), tenancy.ID(tenantID), func(ctx context.Context) error {
			return repo.UpdateByID(ctx, tenancy.ID(tenantID), memberid.ID(membershipID), func(m *membership.Membership) (bool, error) {
				if err := hold(ctx); err != nil {
					return false, err
				}
				if err := m.UpdateProfile("Regional Head", "Sales", staleProfileMessage, time.Now()); err != nil {
					return false, err
				}
				return true, nil
			})
		})
	})
}

func TestSafety_MembershipRowLock_ProfileEditCannotUndoRoleRevoke(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "rowlock-role")
	exec := f.CreateMember(t, owner, "exec")
	execRole := f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive)
	f.AssignRole(t, owner.AccessToken, exec.MembershipID, execRole)

	profile := slowProfileUpdate(t, f, owner.TenantID, exec.MembershipID)
	r, revoked := f.SendInBackground(t, http.MethodDelete, "/api/v1/users/"+exec.MembershipID+"/roles/"+execRole, owner.AccessToken, nil)
	profile.requireQueued(t, f, membershipRowLoad, revoked)
	if r.Status != http.StatusOK {
		t.Fatalf("revoke: %d %s", r.Status, r.Body)
	}
	u := f.GetUser(t, owner.AccessToken, exec.MembershipID)
	if slices.Contains(u.RoleIDs, execRole) {
		t.Fatalf("the member still holds the revoked role %v: a profile edit undid an authority decision that was answered 204", u.RoleIDs)
	}
	if u.StatusMessage != staleProfileMessage {
		t.Errorf("the profile edit itself was lost: status message %q", u.StatusMessage)
	}
}

func TestSafety_MembershipRowLock_ProfileEditCannotUndoDeactivate(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "rowlock-deact")
	exec := f.CreateMember(t, owner, "exec")
	f.AssignRole(t, owner.AccessToken, exec.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))

	profile := slowProfileUpdate(t, f, owner.TenantID, exec.MembershipID)
	r, deactivated := f.SendInBackground(t, http.MethodPost, "/api/v1/users/"+exec.MembershipID+"/departures", owner.AccessToken,
		ports.MarkUserLeftRequest{Reason: "row lock race"})
	profile.requireQueued(t, f, membershipRowLoad, deactivated)
	if r.Status != http.StatusOK {
		t.Fatalf("deactivate: %d %s", r.Status, r.Body)
	}
	if u := f.GetUser(t, owner.AccessToken, exec.MembershipID); u.Status != "left" {
		t.Fatalf("status = %q after a 204 deactivate: a profile edit reactivated the member", u.Status)
	}
}

// TestSafety_MembershipRowLock_ProfileEditCannotLeaveTenantWithoutOwner is the
// no-malice interleaving: HR edits owner O1's profile (loaded while O1 was
// inactive); meanwhile O2 reactivates O1 and O1 deactivates O2. The stale
// profile write must not put O1 back to inactive: the tenant keeps an owner.
func TestSafety_MembershipRowLock_ProfileEditCannotLeaveTenantWithoutOwner(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	o2 := f.RegisterAndLogin(t, "rowlock-owner")
	ownerRole := f.RoleIDByName(t, o2.AccessToken, role.SystemRoles.Tenant.CompanyOwner)
	o1 := f.AddSecondOwner(t, o2, "owner-one")
	adminM := f.CreateMember(t, o2, "observer")
	f.AssignRole(t, o2.AccessToken, adminM.MembershipID, f.RoleIDByName(t, o2.AccessToken, role.SystemRoles.Tenant.Administrator))
	observer := f.LoginToken(t, adminM.Email, adminM.Password)
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+o1.MembershipID+"/departures", o2.AccessToken,
		ports.MarkUserLeftRequest{Reason: "setup: O1 inactive"}); r.Status != http.StatusOK {
		t.Fatalf("deactivate O1: %d %s", r.Status, r.Body)
	}

	profile := slowProfileUpdate(t, f, o2.TenantID, o1.MembershipID)
	// LeadKart staff reactivate O1 (an owner's reactivation is theirs, RR2-C1): the request
	// queues behind the stale profile load, which commits first. Then O1 (now active, signed in
	// with the temporary password) deactivates O2.
	reactivate, reactivated := f.SendInBackgroundWith(t, http.MethodPost, "/api/v1/users/"+o1.MembershipID+"/reactivate", f.StaffOperator(t), nil, hosttest.ScopeHdr(o2.TenantID))
	profile.requireQueued(t, f, membershipRowLoad, reactivated)
	if reactivate.Status != http.StatusCreated {
		t.Fatalf("reactivate O1: %d %s", reactivate.Status, reactivate.Body)
	}
	o1Tok := f.SignInAfterReactivation(t, o1.PersonID, o1.Email, hosttest.DecodeInto[ports.ReactivateUserResponse](t, reactivate.Body).TemporaryPassword)
	deactivate := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+o2.MembershipID+"/departures", o1Tok,
		ports.MarkUserLeftRequest{Reason: "owner swap"})
	if deactivate.Status != http.StatusOK {
		t.Fatalf("O1 deactivates O2: %d %s", deactivate.Status, deactivate.Body)
	}
	if got := f.ActiveOwners(t, observer, ownerRole); got < 1 {
		t.Fatalf("the tenant has no active owner left (%d): a stale profile write overwrote the reactivation", got)
	}
}

// TestHTTP_Overrides_DuplicateRevokedIsOneAndOverlapIsAFieldError: the same
// revoked name twice is accepted (stored once, no 500); a name in both lists
// answers 422 validation_failed naming the field, and changes nothing.
func TestHTTP_Overrides_DuplicateRevokedIsOneAndOverlapIsAFieldError(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "overrides-dup")
	exec := f.CreateMember(t, owner, "exec")
	f.AssignRole(t, owner.AccessToken, exec.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	const name = "crm.leads.read"
	path := "/api/v1/users/" + exec.MembershipID + "/permission-overrides"

	r := f.AuthedJSON(t, http.MethodPatch, path, owner.AccessToken,
		ports.ReplaceUserPermissionOverridesRequest{Granted: []string{}, Revoked: []string{name, name}})
	if r.Status != http.StatusOK {
		t.Fatalf("duplicate revoked name: %d %s, want 200", r.Status, r.Body)
	}
	r = f.AuthedJSON(t, http.MethodPatch, path, owner.AccessToken,
		ports.ReplaceUserPermissionOverridesRequest{Granted: []string{name}, Revoked: []string{name}})
	if r.Status != http.StatusUnprocessableEntity {
		t.Fatalf("name in both lists: %d %s, want 422", r.Status, r.Body)
	}
	er := hosttest.DecodeError(t, r.Body)
	if er.Error != "validation_failed" || len(er.Errors["revoked"]) != 1 || er.Errors["revoked"][0] != "also_granted" {
		t.Fatalf("422 body = %s, want validation_failed with errors.revoked = [also_granted]", r.Body)
	}
}

// TestSafety_LoginRowLock_StampRotationCannotRevertAPasswordChange: the login aggregate is
// persisted whole (UpdateMembershipLogin rewrites every column), so a writer holding a stale
// load — here a stamp rotation — must not write back the old password hash over a password
// change that committed meanwhile (ADR 0079 amendment: the credential is the company's login).
func TestSafety_LoginRowLock_StampRotationCannotRevertAPasswordChange(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "personlock")
	tx := pg.NewTransactor(f.Pool)
	logins := adapters.NewLoginRepository(f.Pool, tx)
	ownerLogin := login.Owner{MembershipID: memberid.ID(owner.MembershipID), PersonID: person.ID(owner.PersonID), TenantID: tenancy.ID(owner.TenantID)}

	rotation := holdRowLock(t, "slow stamp rotation", func(hold func(context.Context) error) error {
		return tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
			return logins.UpdateByID(ctx, ownerLogin, func(l *login.Login) (bool, error) {
				if err := hold(ctx); err != nil {
					return false, err
				}
				return true, l.RotateSecurityStamp("role_revoked", person.NewSecurityStamp(ids.NewV7()), time.Now())
			})
		})
	})
	newPassword := owner.Password + "-v2"
	r, changed := f.SendInBackground(t, http.MethodPost, "/api/v1/auth/change-password", owner.AccessToken,
		ports.ChangePasswordRequest{CurrentPassword: owner.Password, NewPassword: newPassword})
	rotation.requireQueued(t, f, loginRowLoad, changed)
	if r.Status != http.StatusNoContent {
		t.Fatalf("change-password: %d %s", r.Status, r.Body)
	}
	if lr := f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: owner.Email, Password: newPassword, DeviceLabel: "http"}); lr.Status != http.StatusOK {
		t.Fatalf("login with the NEW password: %d %s — a stale login write reverted the password change", lr.Status, lr.Body)
	}
}

// TestSafety_PersonChangeGuard_ReactivationCannotCommitBetweenTheCheckAndTheChange:
// the guard lists a person's memberships and, finding no active one, used to
// apply the person-level change with no lock at all, so a reactivation of that
// person in another tenant could commit between the check and the change and
// leave that tenant with an owner nobody guarded. The guard now holds the person
// row for the change (reactivation takes the same row first), so the membership
// set the guard checked is the set the change sees.
func TestSafety_PersonChangeGuard_ReactivationCannotCommitBetweenTheCheckAndTheChange(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	q := f.RegisterAndLogin(t, "guard-race")
	p := f.AddSecondOwner(t, q, "owner-p")
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+p.MembershipID+"/departures", q.AccessToken,
		ports.MarkUserLeftRequest{Reason: "setup: P inactive"}); r.Status != http.StatusOK {
		t.Fatalf("deactivate P: %d %s", r.Status, r.Body)
	}
	tx := pg.NewTransactor(f.Pool)
	memberships := adapters.NewMembershipRepository(f.Pool, tx)
	guard := command.NewPersonChangeGuard(tx, adapters.NewAuthorityLockPG(), memberships, adapters.NewRoleRepository(f.Pool, tx),
		adapters.NewPersonRepository(f.Pool, tx), adapters.NewLoginRepository(f.Pool, tx), testNewStamp, time.Now)

	var activeDuringChange bool
	change := holdRowLock(t, "guard.Run", func(hold func(context.Context) error) error {
		return guard.Run(t.Context(), person.ID(p.PersonID), func(ctx context.Context) error {
			if err := hold(ctx); err != nil {
				return err
			}
			// Read what is COMMITTED right now, from outside the guard's transaction.
			all, err := memberships.ListAllForPerson(t.Context(), person.ID(p.PersonID))
			if err != nil {
				return err
			}
			for _, m := range all {
				activeDuringChange = activeDuringChange || m.Status() == membership.StatusActive
			}
			return nil
		})
	})
	// an owner's reactivation is staff's (RR2-C1)
	r, reactivated := f.SendInBackgroundWith(t, http.MethodPost, "/api/v1/users/"+p.MembershipID+"/reactivate", f.StaffOperator(t), nil, hosttest.ScopeHdr(q.TenantID))
	change.requireQueued(t, f, personRowLoad, reactivated)
	if r.Status != http.StatusCreated {
		t.Fatalf("reactivate P: %d %s, want 201 (it may only wait for the guarded change, not fail)", r.Status, r.Body)
	}
	if activeDuringChange {
		t.Fatal("a reactivation committed while the guard was applying a person-level change it had checked against a membership set without it")
	}
}
