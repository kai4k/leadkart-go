//go:build integration

// arch-test:no-timeout-needed — startWiredPostgresForHTTP uses context.WithTimeout(90s)
//   internally; per-request HTTP uses t.Context().
//
// arch-test:raw-sql-justified — the account kinds a login can meet (deactivated,
//   suspended) have no HTTP path in this module; they are set by UPDATE, and the
//   idempotency table is read to prove nothing was stored.

// ADR 0068 D11/D12 through the REAL public chain (buildPublicChain, the constructor
// main uses): the other e2e fixtures serve the bare mux and never see the limiters,
// the client-address handling or the idempotency middleware.
package main

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	inventoryapp "github.com/leadkart/leadkart-go/internal/inventory/app"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
)

// newE2EChainFixture is newE2EFixtureWith behind buildPublicChain: trusted BFF at
// loopback, generous route limits (the parity runs send dozens of logins) and the
// caller's own config tweaks. Each caller picks a distinct X-Forwarded-For so its
// requests land in its own limiter bucket.
func newE2EChainFixture(t *testing.T, mutate func(*config.AppConfig)) (e2eFixture, identityWiring) {
	t.Helper()
	return newE2EChainFixtureOf(t, mutate, func(pool *pgxpool.Pool, _ identityWiring) (crmapp.Application, ordersapp.Application, []serverOption) {
		return crmapp.Application{}, wireOrders(depsOf(pool, nil)), nil
	})
}

// newE2EChainFixtureOf is newE2EChainFixture with the CRM and Orders modules and the server options
// compose builds (a test that needs the real CRM, or a module wired over another).
func newE2EChainFixtureOf(t *testing.T, mutate func(*config.AppConfig),
	compose func(*pgxpool.Pool, identityWiring) (crmapp.Application, ordersapp.Application, []serverOption),
) (e2eFixture, identityWiring) {
	t.Helper()
	return newE2EChainFixtureWith(t, mutate, compose, nil)
}

// newE2EChainFixtureWith is newE2EChainFixtureOf with Inventory composed by inventoryOf (nil: the host's
// own wiring on the fixture's pool), for a test that serves Inventory from a pool of its own.
func newE2EChainFixtureWith(t *testing.T, mutate func(*config.AppConfig),
	compose func(*pgxpool.Pool, identityWiring) (crmapp.Application, ordersapp.Application, []serverOption),
	inventoryOf func(*pgxpool.Pool) inventoryapp.Application,
) (e2eFixture, identityWiring) {
	t.Helper()
	pool := startWiredPostgresForHTTP(t)
	cfg := config.Defaults()
	cfg.JWT = config.JWTConfig{KeyID: "test-k1", SigningKey: "0123456789abcdef0123456789abcdef"}
	cfg.HTTP.TrustedProxies = "127.0.0.0/8"
	cfg.RateLimit.Login = config.RouteLimit{PerMinute: 60000, Burst: 1000}
	// The Go e2e harness runs staff MFA optional (spec "Two-step sign-in: order and modes"): a person
	// with a factor is asked, nobody is forced to enrol; the enrolment tests set required.
	cfg.Identity.StaffMfa = config.StaffMfaOptional
	if mutate != nil {
		mutate(&cfg)
	}
	wiring, err := wireIdentity(newHostDeps(pool, newTestHybridCache(t), nil, time.Now), cfg)
	if err != nil {
		t.Fatalf("wireIdentity: %v", err)
	}
	// as main: the writes the chain refuses before routing are audited over the live route table
	routes := &routeIndex{}
	mw, err := buildPublicChain(cfg, silentLogger(), idempotency.NewPostgresStore(pool), wiring.Issuer, time.Now,
		newRefusalAudit(audit.NewWriter(pool, silentLogger(), time.Now), silentLogger(), otel.GetMeterProvider().Meter("leadkart/api"), wiring.Issuer, wiring.StampValidator, routes, time.Now))
	if err != nil {
		t.Fatalf("buildPublicChain: %v", err)
	}
	crm, orders, opts := compose(pool, wiring)
	// Inventory's catalogue kinds wired, as cmd/api wires them, so the catalogue e2e reaches its handlers.
	inventory := wireInventory(depsOf(pool, nil))
	if inventoryOf != nil {
		inventory = inventoryOf(pool)
	}
	srv := httptest.NewServer(mw(newServer(silentLogger(), wiring.App, wirePlatform(depsOf(pool, time.Now)), inventory, crm, wireTasks(depsOf(pool, nil)), wireDispatch(depsOf(pool, nil)), orders, wireNotifications(depsOf(pool, nil)), wireCompanySettings(depsOf(pool, nil)), wiring.Issuer, wiring.StampValidator, append(opts, withBulkImports(wiring.BulkImport), withRouteIndex(routes), withStepUpWindow(cfg.Identity.StaffMfa == config.StaffMfaRequired, wiring.StampValidator.HoldsSecondFactor))...)))
	t.Cleanup(srv.Close)
	return e2eFixture{URL: srv.URL, Issuer: wiring.Issuer, Pool: pool, app: wiring.App, persons: wiring.Persons, stamps: wiring.StampCache}, wiring
}

// surface is everything a client can see of one answer, minus what legitimately
// differs per request (Date, the correlation id) and Retry-After, which is a
// countdown to a wall-clock instant and is compared separately with a tolerance.
type surface struct {
	status int
	body   string
	header string
}

func surfaceOf(r httpResp) surface {
	h := r.header.Clone()
	for _, k := range []string{"Date", "X-Correlation-Id", "Retry-After"} {
		h.Del(k)
	}
	lines := make([]string, 0, len(h))
	for k, v := range h {
		lines = append(lines, k+": "+strings.Join(v, ", "))
	}
	sort.Strings(lines)
	return surface{status: r.status, body: strings.TrimSpace(string(r.body)), header: strings.Join(lines, "\n")}
}

func retryAfter(t *testing.T, r httpResp) int {
	t.Helper()
	if r.status != http.StatusLocked && r.status != http.StatusServiceUnavailable {
		return 0
	}
	v, err := strconv.Atoi(r.header.Get("Retry-After"))
	if err != nil || v < 1 {
		t.Fatalf("status %d without a usable Retry-After: %q", r.status, r.header.Get("Retry-After"))
	}
	return v
}

type loginKind struct {
	name, email, password string
	xff                   string
}

// seedLoginKinds creates one address of every kind a login can meet.
func seedLoginKinds(t *testing.T, f e2eFixture) []loginKind {
	t.Helper()
	known := f.registerOnly(t, "known")
	deactivated := f.registerOnly(t, "deact")
	suspended := f.registerOnly(t, "susp")
	for _, q := range []struct{ sql, email string }{
		{`UPDATE identity.persons SET is_active = false WHERE email = $1`, deactivated.Email},
		// A global suspension (fix round 13, item 1): the person is "active", the flag is the ban.
		{`UPDATE identity.persons SET is_globally_suspended = true, global_suspension_reason = 'parity', globally_suspended_at = now() WHERE email = $1`, suspended.Email},
	} {
		if _, err := f.Pool.Exec(t.Context(), q.sql, q.email); err != nil {
			t.Fatalf("seed kind: %v", err)
		}
	}
	// A person with no membership at all (off-boarded): added through the repository. They hold
	// no login (a login is a company's, ADR 0079 amendment), so any password is a wrong one.
	const noMemberPassword = "Correct-Horse-Battery-9!x"
	noMemberEmail := "nomember-" + ids.NewV7().String()[24:] + "@e2e.test"
	addr, _ := email.New(noMemberEmail)
	p, err := person.New(person.ID(ids.NewV7().String()), addr, "No", "Member", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.persons.Add(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	unknown := "nobody-" + ids.NewV7().String()[24:] + "@e2e.test"
	return []loginKind{
		{"known", known.Email, known.Password, "198.51.100.11"},
		{"deactivated", deactivated.Email, deactivated.Password, "198.51.100.12"},
		{"no membership", noMemberEmail, noMemberPassword, "198.51.100.14"},
		{"suspended", suspended.Email, suspended.Password, "198.51.100.17"},
		{"unknown", unknown, "Whatever-1-password", "198.51.100.15"},
	}
}

func (f e2eFixture) loginAs(t *testing.T, k loginKind, password string) httpResp {
	t.Helper()
	return f.doWithHeaders(t, http.MethodPost, "/api/v1/auth/login", "",
		ports.LoginRequest{Email: k.email, Password: password, DeviceLabel: "parity"},
		map[string]string{"X-Forwarded-For": k.xff})
}

// assertLockCountdown pins a Retry-After to the lock it counts down: the lock is
// person.LockoutDuration long and was set at some instant in [crossStart, done], so
// the advertised seconds are within [LockoutDuration - ceil(done-crossStart),
// LockoutDuration]. The tolerance is the measured duration of the run, never a guess.
func assertLockCountdown(t *testing.T, what string, got int, crossStart, done time.Time) {
	t.Helper()
	full := int(person.LockoutDuration.Seconds())
	elapsed := int(math.Ceil(done.Sub(crossStart).Seconds()))
	if got > full || got < full-elapsed {
		t.Errorf("%s: Retry-After = %d, want within [%d, %d] (lock %ds, run took <= %ds)", what, got, full-elapsed, full, full, elapsed)
	}
}

// Through the real chain, every kind of address answers every failed attempt the
// same: status, full body and every header (the countdown within a few seconds),
// for twelve sequential wrong passwords (the tenth locks) and for the correct
// password after the lock.
func TestE2E_Login_EveryAddressKindAnswersIdenticallyThroughTheRealChain(t *testing.T) {
	f, _ := newE2EChainFixture(t, nil)
	kinds := seedLoginKinds(t, f)
	const attempts = 12

	type run struct {
		answers []httpResp
		afterOK httpResp // the correct password, once locked
		// crossStart is the instant before the threshold-crossing request was sent,
		// done is the instant the last answer arrived: the lock was set between them.
		crossStart, done time.Time
	}
	runs := map[string]run{}
	for _, k := range kinds {
		var r run
		for i := range attempts {
			if i == person.MaxFailedLogins-1 {
				r.crossStart = time.Now()
			}
			r.answers = append(r.answers, f.loginAs(t, k, "Wrong-Password-1!"))
		}
		r.afterOK = f.loginAs(t, k, k.password)
		r.done = time.Now()
		runs[k.name] = r
	}
	ref := runs["unknown"]
	if got := ref.answers[person.MaxFailedLogins-2].status; got != http.StatusUnauthorized {
		t.Fatalf("attempt %d on an unknown address = %d, want 401", person.MaxFailedLogins-1, got)
	}
	if got := ref.answers[person.MaxFailedLogins-1].status; got != http.StatusLocked {
		t.Fatalf("attempt %d on an unknown address = %d, want 423", person.MaxFailedLogins, got)
	}
	for _, k := range kinds {
		r := runs[k.name]
		for i := range attempts {
			if got, want := surfaceOf(r.answers[i]), surfaceOf(ref.answers[i]); got != want {
				t.Errorf("%s, attempt %d:\n got  %+v\n want %+v", k.name, i+1, got, want)
			}
			// Exact: a lock set between crossStart and done, LockoutDuration long, leaves a
			// countdown of at most LockoutDuration (the lock cannot be longer: a phantom
			// lock four seconds too long fails here) and of at least LockoutDuration minus
			// the time the whole run took, rounded up (it cannot be shorter either).
			if i >= person.MaxFailedLogins-1 {
				assertLockCountdown(t, k.name+", attempt "+strconv.Itoa(i+1), retryAfter(t, r.answers[i]), r.crossStart, r.done)
			}
		}
		if got, want := surfaceOf(r.afterOK), surfaceOf(ref.afterOK); got != want || r.afterOK.status != http.StatusLocked {
			t.Errorf("%s, correct password once locked:\n got  %+v\n want %+v (423)", k.name, got, want)
		}
		assertLockCountdown(t, k.name+", correct password once locked", retryAfter(t, r.afterOK), r.crossStart, r.done)
	}
}

// A1: a password over the size bound is answered exactly like a wrong one on every
// kind of address: the same status, body and headers at every attempt of the lockout
// schedule (the threshold-crossing one included), so it is neither a cheaper nor a
// dearer path and reveals nothing. Odd attempts send 1025 bytes, even ones a short
// wrong password; every answer is compared with the same attempt of an unknown
// address that only ever got short wrong passwords.
func TestE2E_Login_OverlongPasswordAnswersLikeAWrongPasswordOnEveryAddressKind(t *testing.T) {
	f, _ := newE2EChainFixture(t, nil)
	kinds := seedLoginKinds(t, f)
	overlong := strings.Repeat("x", 1025)
	const attempts = 12

	unknown := kinds[len(kinds)-1]
	var ref []httpResp
	for range attempts {
		ref = append(ref, f.loginAs(t, unknown, "Wrong-Password-1!"))
	}
	for _, k := range kinds[:len(kinds)-1] {
		for i := range attempts {
			password := "Wrong-Password-1!"
			if i%2 == 0 {
				password = overlong
			}
			got := f.loginAs(t, k, password)
			if g, w := surfaceOf(got), surfaceOf(ref[i]); g != w {
				t.Errorf("%s, attempt %d (over-long=%v):\n got  %+v\n want %+v", k.name, i+1, i%2 == 0, g, w)
			}
		}
	}
	// The over-long password of the unknown kind itself, on a fresh address.
	fresh := loginKind{"unknown2", "nobody2-" + ids.NewV7().String()[24:] + "@e2e.test", "x", "198.51.100.16"}
	for i := range attempts {
		if g, w := surfaceOf(f.loginAs(t, fresh, overlong)), surfaceOf(ref[i]); g != w {
			t.Errorf("unknown address, over-long attempt %d:\n got  %+v\n want %+v", i+1, g, w)
		}
	}
}

// The same ten simultaneous wrong logins, per kind: nine 401s and one 423, with
// identical bodies and headers, whatever the address is.
func TestE2E_Login_ConcurrentWrongPasswordsAnswerIdenticallyForEveryAddressKind(t *testing.T) {
	// One person may have one password check running and eight waiting (ADR 0068 D11
	// addendum 2), so a tenth simultaneous attempt on one account can be refused
	// 503 before it is counted. The subject here is the account's counter, not the
	// person's share of the gate, so two run at once and all ten are admitted.
	f, _ := newE2EChainFixture(t, func(c *config.AppConfig) {
		c.Argon2.MaxPerPerson = 2
	})
	kinds := seedLoginKinds(t, f)
	multiset := func(k loginKind) map[surface]int {
		var (
			wg    sync.WaitGroup
			mu    sync.Mutex
			start = make(chan struct{})
			out   = map[surface]int{}
		)
		for i := range person.MaxFailedLogins {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				// Ten addresses: no address bound exists any more, but the answers must
				// not depend on the address either.
				r, err := f.tryDo(t.Context(), http.MethodPost, "/api/v1/auth/login", "",
					ports.LoginRequest{Email: k.email, Password: "Wrong-Password-1!", DeviceLabel: "parity"},
					map[string]string{"X-Forwarded-For": "203.0.113." + strconv.Itoa(10+i)})
				if err != nil {
					t.Errorf("%s: %v", k.name, err)
					return
				}
				mu.Lock()
				out[surfaceOf(r)]++
				mu.Unlock()
			}()
		}
		close(start)
		wg.Wait()
		return out
	}
	ref := multiset(kinds[len(kinds)-1]) // unknown
	statuses := map[int]int{}
	for s, n := range ref {
		statuses[s.status] += n
	}
	if statuses[http.StatusUnauthorized] != person.MaxFailedLogins-1 || statuses[http.StatusLocked] != 1 {
		t.Fatalf("unknown address: %v, want nine 401 and one 423", statuses)
	}
	for _, k := range kinds[:len(kinds)-1] {
		got := multiset(k)
		if len(got) != len(ref) {
			t.Errorf("%s: %d distinct answers, unknown has %d: %v vs %v", k.name, len(got), len(ref), got, ref)
			continue
		}
		for s, n := range ref {
			if got[s] != n {
				t.Errorf("%s: answer %+v seen %d times, unknown %d times", k.name, s, got[s], n)
			}
		}
	}
}

// With every Argon2 slot taken, every login branch answers the same 503 (an
// existence oracle if only some did), and the other password routes refuse too,
// through the production wiring. Releasing the slots restores service.
func TestE2E_PasswordRoutes_Answer503WhenTheArgonGateIsSaturated(t *testing.T) {
	f, wiring := newE2EChainFixture(t, func(c *config.AppConfig) {
		c.Argon2 = config.Argon2Config{MaxConcurrent: 2, QueueTimeout: 100 * time.Millisecond}
	})
	admin := f.registerAndLogin(t, "gate")
	operator := f.mintPlatformTokenWith(t, nil, true) // super user: holds platform.tenants.create
	xff := map[string]string{"X-Forwarded-For": "198.51.100.21"}

	var held []func()
	for range wiring.ArgonGate.Size() {
		release, err := wiring.ArgonGate.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, release)
	}
	release := func() {
		for _, r := range held {
			r()
		}
		held = nil
	}
	defer release()

	unknown := "nobody-" + ids.NewV7().String()[24:] + "@e2e.test"
	login := func(addr, pw string) httpResp {
		return f.doWithHeaders(t, http.MethodPost, "/api/v1/auth/login", "", ports.LoginRequest{Email: addr, Password: pw, DeviceLabel: "gate"}, xff)
	}
	answers := map[string]httpResp{
		"real, correct password": login(admin.Email, admin.Password),
		"real, wrong password":   login(admin.Email, "Wrong-Password-1!"),
		"unknown address":        login(unknown, "Wrong-Password-1!"),
	}
	var ref surface
	for name, r := range answers {
		if r.status != http.StatusServiceUnavailable || retryAfter(t, r) != 2 || decodeError(t, r.body).Error != ports.ErrCodeServiceBusy {
			t.Fatalf("login (%s) = %d %s retry-after %q; want 503 service_busy, Retry-After 2", name, r.status, r.body, r.header.Get("Retry-After"))
		}
		if ref == (surface{}) {
			ref = surfaceOf(r)
		} else if got := surfaceOf(r); got != ref {
			t.Errorf("login (%s) differs from the others: %+v vs %+v", name, got, ref)
		}
	}

	token := admin.AccessToken
	for name, r := range map[string]httpResp{
		"change password": f.doWithHeaders(t, http.MethodPost, "/api/v1/auth/change-password", token,
			ports.ChangePasswordRequest{CurrentPassword: admin.Password, NewPassword: "A-Brand-New-Passphrase-77!"}, xff),
		"create user": f.doWithHeaders(t, http.MethodPost, "/api/v1/users", token,
			ports.CreateUserRequest{Email: "gate-user-" + ids.NewV7().String()[24:] + "@e2e.test", Password: "Tr0ub4dor&3-fresh-passphrase", FirstName: "G", LastName: "U"}, xff),
		"register tenant": f.doWithHeaders(t, http.MethodPost, "/api/v1/tenants", operator,
			ports.RegisterTenantRequest{
				Slug: "gate-" + ids.NewV7().String()[24:], LegalName: "Gate Pharma Pvt Ltd", DisplayName: "Gate",
				AdminEmail: "gate-admin-" + ids.NewV7().String()[24:] + "@e2e.test", AdminPassword: "Tr0ub4dor&3-fresh-passphrase",
				AdminFirstName: "G", AdminLastName: "A",
			}, xff),
	} {
		if r.status != http.StatusServiceUnavailable || decodeError(t, r.body).Error != ports.ErrCodeServiceBusy {
			t.Errorf("%s with the gate saturated = %d %s, want 503 service_busy", name, r.status, r.body)
		}
	}

	release()
	if r := login(admin.Email, admin.Password); r.status != http.StatusOK {
		t.Fatalf("login after the slots were freed = %d %s", r.status, r.body)
	}
	// The refused change-password changed nothing: the old password still works.
	if r := login(admin.Email, "A-Brand-New-Passphrase-77!"); r.status == http.StatusOK {
		t.Fatal("the password changed although the gate refused")
	}
}

// Password work is fair per PERSON (owner rule 2026-11-29: never per address; it was per
// client in fix round 12) and part of the gate is kept for signed-in users, through the
// production wiring. A person whose check is running waits their turn and, past the
// queue timeout, gets the same 503 on every login branch (an unknown address alike);
// another person behind the SAME address is served; and with anonymous work filling its
// share, a signed-in change-password still gets a slot.
func TestE2E_PasswordWork_IsFairPerPersonAndSignedInWorkKeepsItsShare(t *testing.T) {
	f, wiring := newE2EChainFixture(t, func(c *config.AppConfig) {
		c.Argon2 = config.Argon2Config{MaxConcurrent: 6, QueueTimeout: 100 * time.Millisecond, MaxPerPerson: 1, ReservedAuthenticated: 2}
	})
	admin := f.registerAndLogin(t, "fair")
	colleague := f.registerAndLogin(t, "fair-colleague")
	unknown := "nobody-" + ids.NewV7().String()[24:] + "@e2e.test"
	const office = "198.51.100.50"
	login := func(addr, pw, xff string) httpResp {
		return f.doWithHeaders(t, http.MethodPost, "/api/v1/auth/login", "", ports.LoginRequest{Email: addr, Password: pw, DeviceLabel: "fair"},
			map[string]string{"X-Forwarded-For": xff})
	}
	hold := func(keys ...string) (release func()) {
		var held []func()
		for _, key := range keys {
			r, err := wiring.ArgonGate.Acquire(argon2.WithPerson(t.Context(), key))
			if err != nil {
				t.Fatalf("holding a slot for %s: %v", key, err)
			}
			held = append(held, r)
		}
		var once sync.Once
		return func() {
			once.Do(func() {
				for _, r := range held {
					r()
				}
			})
		}
	}
	keyOf := func(addr string) string {
		e, err := email.New(addr)
		if err != nil {
			t.Fatal(err)
		}
		return command.SignInPersonKey(e)
	}

	// The admin (and the unknown address) each have a check running: their next login, on
	// EVERY branch, waits out the queue and is the same 503.
	releaseA := hold(keyOf(admin.Email), keyOf(unknown))
	defer releaseA()
	var ref surface
	for name, r := range map[string]httpResp{
		"real, correct": login(admin.Email, admin.Password, office),
		"real, wrong":   login(admin.Email, "Wrong-Password-1!", office),
		"unknown":       login(unknown, "Wrong-Password-1!", office),
	} {
		if r.status != http.StatusServiceUnavailable || decodeError(t, r.body).Error != ports.ErrCodeServiceBusy {
			t.Fatalf("login (%s) of a person at their cap = %d %s, want 503 service_busy", name, r.status, r.body)
		}
		if ref == (surface{}) {
			ref = surfaceOf(r)
		} else if got := surfaceOf(r); got != ref {
			t.Errorf("login (%s) differs: %+v vs %+v", name, got, ref)
		}
	}
	// Another person behind the same address is served: the address bounds nothing.
	if r := login(colleague.Email, colleague.Password, office); r.status != http.StatusOK {
		t.Fatalf("a colleague's login from the same address = %d %s, want 200", r.status, r.body)
	}
	// A refused attempt counted nothing against the account: the password still works.
	releaseA()
	last := login(admin.Email, admin.Password, office)
	if last.status != http.StatusOK {
		t.Fatalf("login after the client's operations finished = %d %s", last.status, last.body)
	}
	// One device at a time: that sign-in is the admin's one session now.
	var session ports.LoginResponse
	if err := json.Unmarshal(last.body, &session); err != nil {
		t.Fatal(err)
	}

	// Anonymous load fills the anonymous share (6 slots - 2 reserved = 4): login is refused,
	// a signed-in change-password still gets a reserved slot.
	releaseB := hold("load-1", "load-2", "load-3", "load-4")
	defer releaseB()
	if r := login(admin.Email, admin.Password, "198.51.100.52"); r.status != http.StatusServiceUnavailable {
		t.Fatalf("login with the anonymous share full = %d %s, want 503", r.status, r.body)
	}
	r := f.doWithHeaders(t, http.MethodPost, "/api/v1/auth/change-password", session.AccessToken,
		ports.ChangePasswordRequest{CurrentPassword: admin.Password, NewPassword: "A-Brand-New-Passphrase-77!"},
		map[string]string{"X-Forwarded-For": "198.51.100.53"})
	if r.status != http.StatusNoContent && r.status != http.StatusOK {
		t.Fatalf("change-password with the anonymous share full = %d %s, want success from the reserved share", r.status, r.body)
	}
}

// POST /auth/change-password checks the current password at most 5 times a minute
// per PERSON: the sixth guess is 429 with a Retry-After, before any password work;
// another person is unaffected, and so is the same person's different client address.
func TestE2E_ChangePassword_IsLimitedPerPerson(t *testing.T) {
	f, _ := newE2EChainFixture(t, nil)
	a := f.registerAndLogin(t, "cpa")
	b := f.registerAndLogin(t, "cpb")
	guess := func(token, xff string) httpResp {
		return f.doWithHeaders(t, http.MethodPost, "/api/v1/auth/change-password", token,
			ports.ChangePasswordRequest{CurrentPassword: "Wrong-Current-1!", NewPassword: "A-Brand-New-Passphrase-77!"},
			map[string]string{"X-Forwarded-For": xff})
	}
	for i := range 5 {
		if r := guess(a.AccessToken, "198.51.100.31"); r.status != http.StatusUnauthorized {
			t.Fatalf("guess %d = %d %s, want 401", i+1, r.status, r.body)
		}
	}
	r := guess(a.AccessToken, "198.51.100.31")
	if r.status != http.StatusTooManyRequests || decodeError(t, r.body).Error != ports.ErrCodeRateLimited || retryAfter429(t, r) < 1 {
		t.Fatalf("sixth guess = %d %s (Retry-After %q), want 429 rate_limited with Retry-After", r.status, r.body, r.header.Get("Retry-After"))
	}
	if r := guess(a.AccessToken, "198.51.100.32"); r.status != http.StatusTooManyRequests {
		t.Fatalf("the same person from another client address = %d, want still 429 (the budget is the person's)", r.status)
	}
	if r := guess(b.AccessToken, "198.51.100.31"); r.status != http.StatusUnauthorized {
		t.Fatalf("another person from the same client address = %d, want 401 (own budget)", r.status)
	}
}

func retryAfter429(t *testing.T, r httpResp) int {
	t.Helper()
	v, err := strconv.Atoi(r.header.Get("Retry-After"))
	if err != nil {
		t.Fatalf("429 without a numeric Retry-After: %q", r.header.Get("Retry-After"))
	}
	return v
}

// X-Command-Id is ignored on the credential routes: the same login sent twice with
// the same key runs twice, is never answered from a stored record, and nothing is
// written to the idempotency table (login answers carry plaintext refresh tokens).
func TestE2E_CommandID_IsIgnoredOnCredentialRoutesAndNothingIsStored(t *testing.T) {
	f, _ := newE2EChainFixture(t, nil)
	admin := f.registerAndLogin(t, "idem")
	key := uuid.NewString()
	var tokens []string
	for range 2 {
		r := f.doWithHeaders(t, http.MethodPost, "/api/v1/auth/login", "",
			ports.LoginRequest{Email: admin.Email, Password: admin.Password, DeviceLabel: "idem"},
			map[string]string{"X-Forwarded-For": "198.51.100.41", idempotency.CommandIDHeader: key})
		if r.status != http.StatusOK || r.header.Get(idempotency.ReplayHeader) != "" {
			t.Fatalf("login with a command id = %d replay=%q, want a fresh 200", r.status, r.header.Get(idempotency.ReplayHeader))
		}
		tokens = append(tokens, string(r.body))
	}
	if tokens[0] == tokens[1] {
		t.Fatal("the second login was served the first one's stored answer")
	}
	// A malformed id on a credential route is ignored too, not a 400.
	r := f.doWithHeaders(t, http.MethodPost, "/api/v1/auth/login", "",
		ports.LoginRequest{Email: admin.Email, Password: "Wrong-Password-1!", DeviceLabel: "idem"},
		map[string]string{"X-Forwarded-For": "198.51.100.41", idempotency.CommandIDHeader: "not-a-uuid"})
	if r.status != http.StatusUnauthorized {
		t.Fatalf("login with a malformed command id = %d, want the ordinary 401", r.status)
	}
	var stored int
	if err := f.Pool.QueryRow(t.Context(), `SELECT count(*) FROM common.command_idempotency`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 0 {
		t.Fatalf("%d idempotency records stored for credential routes", stored)
	}
}
