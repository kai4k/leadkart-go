//go:build integration

// arch-test:no-timeout-needed — startWiredPostgresForHTTP uses context.WithTimeout(90s)
//
//	internally; per-request HTTP uses t.Context().
//
// ADR 0068 D11/D12 through the REAL public chain (buildPublicChain, the constructor
// main uses): the other http fixtures serve the bare mux and never see the limiters,
// the client-address handling or the idempotency middleware.
package ports_test

import (
	"encoding/json"
	stddb "github.com/leadkart/leadkart-go/internal/common/testsupport/stddb"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func retryAfter(t *testing.T, r hosttest.HttpResp) int {
	t.Helper()
	if r.Status != http.StatusLocked && r.Status != http.StatusServiceUnavailable {
		return 0
	}
	v, err := strconv.Atoi(r.Header.Get("Retry-After"))
	if err != nil || v < 1 {
		t.Fatalf("status %d without a usable Retry-After: %q", r.Status, r.Header.Get("Retry-After"))
	}
	return v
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
func TestHTTP_Login_EveryAddressKindAnswersIdenticallyThroughTheRealChain(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixture(t, nil)
	kinds := hosttest.SeedLoginKinds(t, f)
	const attempts = 12

	type run struct {
		answers []hosttest.HttpResp
		afterOK hosttest.HttpResp // the correct password, once locked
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
			r.answers = append(r.answers, f.LoginAs(t, k, "Wrong-Password-1!"))
		}
		r.afterOK = f.LoginAs(t, k, k.Password)
		r.done = time.Now()
		runs[k.Name] = r
	}
	ref := runs["unknown"]
	if got := ref.answers[person.MaxFailedLogins-2].Status; got != http.StatusUnauthorized {
		t.Fatalf("attempt %d on an unknown address = %d, want 401", person.MaxFailedLogins-1, got)
	}
	if got := ref.answers[person.MaxFailedLogins-1].Status; got != http.StatusLocked {
		t.Fatalf("attempt %d on an unknown address = %d, want 423", person.MaxFailedLogins, got)
	}
	for _, k := range kinds {
		r := runs[k.Name]
		for i := range attempts {
			if got, want := hosttest.SurfaceOf(r.answers[i]), hosttest.SurfaceOf(ref.answers[i]); got != want {
				t.Errorf("%s, attempt %d:\n got  %+v\n want %+v", k.Name, i+1, got, want)
			}
			// Exact: a lock set between crossStart and done, LockoutDuration long, leaves a
			// countdown of at most LockoutDuration (the lock cannot be longer: a phantom
			// lock four seconds too long fails here) and of at least LockoutDuration minus
			// the time the whole run took, rounded up (it cannot be shorter either).
			if i >= person.MaxFailedLogins-1 {
				assertLockCountdown(t, k.Name+", attempt "+strconv.Itoa(i+1), retryAfter(t, r.answers[i]), r.crossStart, r.done)
			}
		}
		if got, want := hosttest.SurfaceOf(r.afterOK), hosttest.SurfaceOf(ref.afterOK); got != want || r.afterOK.Status != http.StatusLocked {
			t.Errorf("%s, correct password once locked:\n got  %+v\n want %+v (423)", k.Name, got, want)
		}
		assertLockCountdown(t, k.Name+", correct password once locked", retryAfter(t, r.afterOK), r.crossStart, r.done)
	}
}

// A1: a password over the size bound is answered exactly like a wrong one on every
// kind of address: the same status, body and headers at every attempt of the lockout
// schedule (the threshold-crossing one included), so it is neither a cheaper nor a
// dearer path and reveals nothing. Odd attempts send 1025 bytes, even ones a short
// wrong password; every answer is compared with the same attempt of an unknown
// address that only ever got short wrong passwords.
func TestHTTP_Login_OverlongPasswordAnswersLikeAWrongPasswordOnEveryAddressKind(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixture(t, nil)
	kinds := hosttest.SeedLoginKinds(t, f)
	overlong := strings.Repeat("x", 1025)
	const attempts = 12

	unknown := kinds[len(kinds)-1]
	var ref []hosttest.HttpResp
	for range attempts {
		ref = append(ref, f.LoginAs(t, unknown, "Wrong-Password-1!"))
	}
	for _, k := range kinds[:len(kinds)-1] {
		for i := range attempts {
			password := "Wrong-Password-1!"
			if i%2 == 0 {
				password = overlong
			}
			got := f.LoginAs(t, k, password)
			if g, w := hosttest.SurfaceOf(got), hosttest.SurfaceOf(ref[i]); g != w {
				t.Errorf("%s, attempt %d (over-long=%v):\n got  %+v\n want %+v", k.Name, i+1, i%2 == 0, g, w)
			}
		}
	}
	// The over-long password of the unknown kind itself, on a fresh address.
	fresh := hosttest.LoginKind{Name: "unknown2", Email: "nobody2-" + ids.NewV7().String()[24:] + "@http.test", Password: "x", Xff: "198.51.100.16"}
	for i := range attempts {
		if g, w := hosttest.SurfaceOf(f.LoginAs(t, fresh, overlong)), hosttest.SurfaceOf(ref[i]); g != w {
			t.Errorf("unknown address, over-long attempt %d:\n got  %+v\n want %+v", i+1, g, w)
		}
	}
}

// The same ten simultaneous wrong logins, per kind: nine 401s and one 423, with
// identical bodies and headers, whatever the address is.
func TestHTTP_Login_ConcurrentWrongPasswordsAnswerIdenticallyForEveryAddressKind(t *testing.T) {
	t.Parallel()
	// One person may have one password check running and eight waiting (ADR 0068 D11
	// addendum 2), so a tenth simultaneous attempt on one account can be refused
	// 503 before it is counted. The subject here is the account's counter, not the
	// person's share of the gate, so two run at once and all ten are admitted.
	f, _ := hosttest.NewHTTPChainFixture(t, func(c *config.AppConfig) {
		c.Argon2.MaxPerPerson = 2
	})
	kinds := hosttest.SeedLoginKinds(t, f)
	multiset := func(k hosttest.LoginKind) map[hosttest.Surface]int {
		var (
			wg    sync.WaitGroup
			mu    sync.Mutex
			start = make(chan struct{})
			out   = map[hosttest.Surface]int{}
		)
		for i := range person.MaxFailedLogins {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				// Ten addresses: no address bound exists any more, but the answers must
				// not depend on the address either.
				r, err := f.TryDo(t.Context(), http.MethodPost, "/api/v1/auth/login", "",
					ports.LoginRequest{Email: k.Email, Password: "Wrong-Password-1!", DeviceLabel: "parity"},
					map[string]string{"X-Forwarded-For": "203.0.113." + strconv.Itoa(10+i)})
				if err != nil {
					t.Errorf("%s: %v", k.Name, err)
					return
				}
				mu.Lock()
				out[hosttest.SurfaceOf(r)]++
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
		statuses[s.Status] += n
	}
	if statuses[http.StatusUnauthorized] != person.MaxFailedLogins-1 || statuses[http.StatusLocked] != 1 {
		t.Fatalf("unknown address: %v, want nine 401 and one 423", statuses)
	}
	for _, k := range kinds[:len(kinds)-1] {
		got := multiset(k)
		if len(got) != len(ref) {
			t.Errorf("%s: %d distinct answers, unknown has %d: %v vs %v", k.Name, len(got), len(ref), got, ref)
			continue
		}
		for s, n := range ref {
			if got[s] != n {
				t.Errorf("%s: answer %+v seen %d times, unknown %d times", k.Name, s, got[s], n)
			}
		}
	}
}

// With every Argon2 slot taken, every login branch answers the same 503 (an
// existence oracle if only some did), and the other password routes refuse too,
// through the production wiring. Releasing the slots restores service.
func TestHTTP_PasswordRoutes_Answer503WhenTheArgonGateIsSaturated(t *testing.T) {
	t.Parallel()
	f, wiring := hosttest.NewHTTPChainFixture(t, func(c *config.AppConfig) {
		c.Argon2 = config.Argon2Config{MaxConcurrent: 2, QueueTimeout: 100 * time.Millisecond}
	})
	admin := f.RegisterAndLogin(t, "gate")
	operator := f.MintPlatformTokenWith(t, nil, true) // super user: holds platform.tenants.create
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

	unknown := "nobody-" + ids.NewV7().String()[24:] + "@http.test"
	login := func(addr, pw string) hosttest.HttpResp {
		return f.DoWithHeaders(t, http.MethodPost, "/api/v1/auth/login", "", ports.LoginRequest{Email: addr, Password: pw, DeviceLabel: "gate"}, xff)
	}
	answers := map[string]hosttest.HttpResp{
		"real, correct password": login(admin.Email, admin.Password),
		"real, wrong password":   login(admin.Email, "Wrong-Password-1!"),
		"unknown address":        login(unknown, "Wrong-Password-1!"),
	}
	var ref hosttest.Surface
	for name, r := range answers {
		if r.Status != http.StatusServiceUnavailable || retryAfter(t, r) != 2 || hosttest.DecodeError(t, r.Body).Error != ports.ErrCodeServiceBusy {
			t.Fatalf("login (%s) = %d %s retry-after %q; want 503 service_busy, Retry-After 2", name, r.Status, r.Body, r.Header.Get("Retry-After"))
		}
		if ref == (hosttest.Surface{}) {
			ref = hosttest.SurfaceOf(r)
		} else if got := hosttest.SurfaceOf(r); got != ref {
			t.Errorf("login (%s) differs from the others: %+v vs %+v", name, got, ref)
		}
	}

	token := admin.AccessToken
	for name, r := range map[string]hosttest.HttpResp{
		"change password": f.DoWithHeaders(t, http.MethodPost, "/api/v1/auth/change-password", token,
			ports.ChangePasswordRequest{CurrentPassword: admin.Password, NewPassword: "A-Brand-New-Passphrase-77!"}, xff),
		"create user": f.DoWithHeaders(t, http.MethodPost, "/api/v1/users", token,
			ports.CreateUserRequest{Email: "gate-user-" + ids.NewV7().String()[24:] + "@http.test", Password: "Tr0ub4dor&3-fresh-passphrase", FirstName: "G", LastName: "U"}, xff),
		"register tenant": f.DoWithHeaders(t, http.MethodPost, "/api/v1/tenants", operator,
			ports.RegisterTenantRequest{
				Slug: "gate-" + ids.NewV7().String()[24:], LegalName: "Gate Pharma Pvt Ltd", DisplayName: "Gate",
				AdminEmail: "gate-admin-" + ids.NewV7().String()[24:] + "@http.test", AdminPassword: "Tr0ub4dor&3-fresh-passphrase",
				AdminFirstName: "G", AdminLastName: "A",
			}, xff),
	} {
		if r.Status != http.StatusServiceUnavailable || hosttest.DecodeError(t, r.Body).Error != ports.ErrCodeServiceBusy {
			t.Errorf("%s with the gate saturated = %d %s, want 503 service_busy", name, r.Status, r.Body)
		}
	}

	release()
	if r := login(admin.Email, admin.Password); r.Status != http.StatusOK {
		t.Fatalf("login after the slots were freed = %d %s", r.Status, r.Body)
	}
	// The refused change-password changed nothing: the old password still works.
	if r := login(admin.Email, "A-Brand-New-Passphrase-77!"); r.Status == http.StatusOK {
		t.Fatal("the password changed although the gate refused")
	}
}

// Password work is fair per PERSON (owner rule 2026-11-29: never per address; it was per
// client in fix round 12) and part of the gate is kept for signed-in users, through the
// production wiring. A person whose check is running waits their turn and, past the
// queue timeout, gets the same 503 on every login branch (an unknown address alike);
// another person behind the SAME address is served; and with anonymous work filling its
// share, a signed-in change-password still gets a slot.
func TestHTTP_PasswordWork_IsFairPerPersonAndSignedInWorkKeepsItsShare(t *testing.T) {
	t.Parallel()
	f, wiring := hosttest.NewHTTPChainFixture(t, func(c *config.AppConfig) {
		c.Argon2 = config.Argon2Config{MaxConcurrent: 6, QueueTimeout: 100 * time.Millisecond, MaxPerPerson: 1, ReservedAuthenticated: 2}
	})
	admin := f.RegisterAndLogin(t, "fair")
	colleague := f.RegisterAndLogin(t, "fair-colleague")
	unknown := "nobody-" + ids.NewV7().String()[24:] + "@http.test"
	const office = "198.51.100.50"
	login := func(addr, pw, xff string) hosttest.HttpResp {
		return f.DoWithHeaders(t, http.MethodPost, "/api/v1/auth/login", "", ports.LoginRequest{Email: addr, Password: pw, DeviceLabel: "fair"},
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
	var ref hosttest.Surface
	for name, r := range map[string]hosttest.HttpResp{
		"real, correct": login(admin.Email, admin.Password, office),
		"real, wrong":   login(admin.Email, "Wrong-Password-1!", office),
		"unknown":       login(unknown, "Wrong-Password-1!", office),
	} {
		if r.Status != http.StatusServiceUnavailable || hosttest.DecodeError(t, r.Body).Error != ports.ErrCodeServiceBusy {
			t.Fatalf("login (%s) of a person at their cap = %d %s, want 503 service_busy", name, r.Status, r.Body)
		}
		if ref == (hosttest.Surface{}) {
			ref = hosttest.SurfaceOf(r)
		} else if got := hosttest.SurfaceOf(r); got != ref {
			t.Errorf("login (%s) differs: %+v vs %+v", name, got, ref)
		}
	}
	// Another person behind the same address is served: the address bounds nothing.
	if r := login(colleague.Email, colleague.Password, office); r.Status != http.StatusOK {
		t.Fatalf("a colleague's login from the same address = %d %s, want 200", r.Status, r.Body)
	}
	// A refused attempt counted nothing against the account: the password still works.
	releaseA()
	last := login(admin.Email, admin.Password, office)
	if last.Status != http.StatusOK {
		t.Fatalf("login after the client's operations finished = %d %s", last.Status, last.Body)
	}
	// One device at a time: that sign-in is the admin's one session now.
	var session ports.LoginResponse
	if err := json.Unmarshal(last.Body, &session); err != nil {
		t.Fatal(err)
	}

	// Anonymous load fills the anonymous share (6 slots - 2 reserved = 4): login is refused,
	// a signed-in change-password still gets a reserved slot.
	releaseB := hold("load-1", "load-2", "load-3", "load-4")
	defer releaseB()
	if r := login(admin.Email, admin.Password, "198.51.100.52"); r.Status != http.StatusServiceUnavailable {
		t.Fatalf("login with the anonymous share full = %d %s, want 503", r.Status, r.Body)
	}
	r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/auth/change-password", session.AccessToken,
		ports.ChangePasswordRequest{CurrentPassword: admin.Password, NewPassword: "A-Brand-New-Passphrase-77!"},
		map[string]string{"X-Forwarded-For": "198.51.100.53"})
	if r.Status != http.StatusNoContent && r.Status != http.StatusOK {
		t.Fatalf("change-password with the anonymous share full = %d %s, want success from the reserved share", r.Status, r.Body)
	}
}

// POST /auth/change-password checks the current password at most 5 times a minute
// per PERSON: the sixth guess is 429 with a Retry-After, before any password work;
// another person is unaffected, and so is the same person's different client address.
func TestHTTP_ChangePassword_IsLimitedPerPerson(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixture(t, nil)
	a := f.RegisterAndLogin(t, "cpa")
	b := f.RegisterAndLogin(t, "cpb")
	guess := func(token, xff string) hosttest.HttpResp {
		return f.DoWithHeaders(t, http.MethodPost, "/api/v1/auth/change-password", token,
			ports.ChangePasswordRequest{CurrentPassword: "Wrong-Current-1!", NewPassword: "A-Brand-New-Passphrase-77!"},
			map[string]string{"X-Forwarded-For": xff})
	}
	for i := range 5 {
		if r := guess(a.AccessToken, "198.51.100.31"); r.Status != http.StatusUnauthorized {
			t.Fatalf("guess %d = %d %s, want 401", i+1, r.Status, r.Body)
		}
	}
	r := guess(a.AccessToken, "198.51.100.31")
	if r.Status != http.StatusTooManyRequests || hosttest.DecodeError(t, r.Body).Error != ports.ErrCodeRateLimited || hosttest.RetryAfter429(t, r) < 1 {
		t.Fatalf("sixth guess = %d %s (Retry-After %q), want 429 rate_limited with Retry-After", r.Status, r.Body, r.Header.Get("Retry-After"))
	}
	if r := guess(a.AccessToken, "198.51.100.32"); r.Status != http.StatusTooManyRequests {
		t.Fatalf("the same person from another client address = %d, want still 429 (the budget is the person's)", r.Status)
	}
	if r := guess(b.AccessToken, "198.51.100.31"); r.Status != http.StatusUnauthorized {
		t.Fatalf("another person from the same client address = %d, want 401 (own budget)", r.Status)
	}
}

// X-Command-Id is ignored on the credential routes: the same login sent twice with
// the same key runs twice, is never answered from a stored record, and nothing is
// written to the idempotency table (login answers carry plaintext refresh tokens).
func TestHTTP_CommandID_IsIgnoredOnCredentialRoutesAndNothingIsStored(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixture(t, nil)
	admin := f.RegisterAndLogin(t, "idem")
	key := uuid.NewString()
	var tokens []string
	for range 2 {
		r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/auth/login", "",
			ports.LoginRequest{Email: admin.Email, Password: admin.Password, DeviceLabel: "idem"},
			map[string]string{"X-Forwarded-For": "198.51.100.41", idempotency.CommandIDHeader: key})
		if r.Status != http.StatusOK || r.Header.Get(idempotency.ReplayHeader) != "" {
			t.Fatalf("login with a command id = %d replay=%q, want a fresh 200", r.Status, r.Header.Get(idempotency.ReplayHeader))
		}
		tokens = append(tokens, string(r.Body))
	}
	if tokens[0] == tokens[1] {
		t.Fatal("the second login was served the first one's stored answer")
	}
	// A malformed id on a credential route is ignored too, not a 400.
	r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/auth/login", "",
		ports.LoginRequest{Email: admin.Email, Password: "Wrong-Password-1!", DeviceLabel: "idem"},
		map[string]string{"X-Forwarded-For": "198.51.100.41", idempotency.CommandIDHeader: "not-a-uuid"})
	if r.Status != http.StatusUnauthorized {
		t.Fatalf("login with a malformed command id = %d, want the ordinary 401", r.Status)
	}
	stored, err := stddb.New(f.Pool).CountCommandIdempotency(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if stored != 0 {
		t.Fatalf("%d idempotency records stored for credential routes", stored)
	}
}
