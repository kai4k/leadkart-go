package person_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// testNow is the deterministic instant test fixtures pass to domain
// factories + mutators per the clock-injection refactor.
var testNow = time.Date(2026, 5, 24, 12, 0, 0, 0, time.UTC)

func mustEmail(t *testing.T, raw string) email.Address {
	t.Helper()
	e, err := email.New(raw)
	if err != nil {
		t.Fatalf("mustEmail(%q): %v", raw, err)
	}
	return e
}

func mustHash(t *testing.T) person.PasswordHash {
	t.Helper()
	h, err := person.NewPasswordHash(
		"$argon2id$v=19$m=19456,t=2,p=1$c2FsdHNhbHRzYWx0$aGFzaGhhc2hoYXNoaGFzaA",
	)
	if err != nil {
		t.Fatalf("mustHash: %v", err)
	}
	return h
}

func newID(t *testing.T) person.ID {
	t.Helper()
	return person.ID(ids.NewV7().String())
}

// ----- Factory: New ---------------------------------------------------------

func TestNewPerson_AcceptsValid(t *testing.T) {
	t.Parallel()

	id := newID(t)
	e := mustEmail(t, "alice@example.com")
	p, err := person.New(id, e, "Alice", "Sharma", mustHash(t), testNow)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if p == nil {
		t.Fatal("New returned nil")
	}
	if p.ID() != id {
		t.Errorf("ID() = %v, want %v", p.ID(), id)
	}
	if !p.Email().Equal(e) {
		t.Errorf("Email mismatch")
	}
	if p.FirstName() != "Alice" {
		t.Errorf("FirstName() = %q", p.FirstName())
	}
	if p.LastName() != "Sharma" {
		t.Errorf("LastName() = %q", p.LastName())
	}
	if p.PasswordHash().IsZero() {
		t.Error("password hash not set")
	}
	if p.SecurityStamp().IsZero() {
		t.Error("security stamp not set on creation")
	}
	if !p.IsActive() {
		t.Error("new Person should default to IsActive=true")
	}
	if !p.CreatedAt().Equal(testNow) {
		t.Errorf("CreatedAt = %v", p.CreatedAt())
	}
}

// Review T4-6 M5: the one composition of a person's name as people read it.
func TestPerson_DisplayName(t *testing.T) {
	t.Parallel()
	p, err := person.New(newID(t), mustEmail(t, "alice@example.com"), "Alice", "Sharma", mustHash(t), testNow)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.DisplayName(); got != "Alice Sharma" {
		t.Errorf("DisplayName() = %q, want Alice Sharma", got)
	}
	for _, c := range []struct{ first, last, want string }{
		{"Alice", "Sharma", "Alice Sharma"},
		{"Ann", "", "Ann"},
		{"", "Rao", "Rao"},
		{"", "", ""},
	} {
		if got := person.JoinName(c.first, c.last); got != c.want {
			t.Errorf("JoinName(%q, %q) = %q, want %q", c.first, c.last, got, c.want)
		}
	}
}

func TestNewPerson_EmitsCreatedEvent(t *testing.T) {
	t.Parallel()

	id := newID(t)
	p, err := person.New(id, mustEmail(t, "a@b.io"), "A", "B", mustHash(t), testNow)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	events := p.PullEvents()
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	created, ok := events[0].(person.CreatedEvent)
	if !ok {
		t.Fatalf("event[0] = %T, want CreatedEvent", events[0])
	}
	if created.PersonID != id {
		t.Errorf("event PersonID = %v, want %v", created.PersonID, id)
	}
}

func TestNewPerson_RejectsInvalid(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		id        person.ID
		email     email.Address
		firstName string
		lastName  string
		hash      person.PasswordHash
	}{
		{"zero id", person.ID(""), mustEmail(t, "a@b.io"), "A", "B", mustHash(t)},
		{"zero email", person.ID(ids.NewV7().String()), email.Address{}, "A", "B", mustHash(t)},
		{"empty first name", person.ID(ids.NewV7().String()), mustEmail(t, "a@b.io"), "", "B", mustHash(t)},
		{"empty last name", person.ID(ids.NewV7().String()), mustEmail(t, "a@b.io"), "A", "", mustHash(t)},
		{"zero hash", person.ID(ids.NewV7().String()), mustEmail(t, "a@b.io"), "A", "B", person.PasswordHash{}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := person.New(tc.id, tc.email, tc.firstName, tc.lastName, tc.hash, testNow)
			if err == nil {
				t.Fatalf("expected error")
			}
			if errs.KindOf(err) != errs.KindInvalidInput {
				t.Errorf("Kind = %v, want KindInvalidInput", errs.KindOf(err))
			}
			if !errors.Is(err, person.ErrInvalid) {
				t.Errorf("expected errors.Is(_, ErrInvalid)")
			}
		})
	}
}

// ----- ChangePassword -------------------------------------------------------

func TestChangePassword_RotatesSecurityStamp(t *testing.T) {
	t.Parallel()

	p := newPerson(t)
	_ = p.PullEvents()
	originalStamp := p.SecurityStamp()

	newHash, _ := person.NewPasswordHash(
		"$argon2id$v=19$m=19456,t=2,p=1$bmV3c2FsdG5ld3NhbHQ$bmV3aGFzaG5ld2hhc2huZXc",
	)
	if err := p.ChangePassword(newHash, testNow); err != nil {
		t.Fatalf("ChangePassword: %v", err)
	}

	if p.SecurityStamp().Equal(originalStamp) {
		t.Fatal("SecurityStamp did not rotate after password change")
	}
	if !p.PasswordHash().IsZero() && p.PasswordHash().String() != newHash.String() {
		t.Errorf("password hash not updated")
	}

	events := p.PullEvents()
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	if _, ok := events[0].(person.PasswordChangedEvent); !ok {
		t.Errorf("event[0] = %T, want PasswordChangedEvent", events[0])
	}
}

func TestChangePassword_RejectsZeroHash(t *testing.T) {
	t.Parallel()
	p := newPerson(t)
	if err := p.ChangePassword(person.PasswordHash{}, testNow); err == nil {
		t.Fatal("expected error on zero hash")
	}
}

// ----- UpdateProfile --------------------------------------------------------

func TestUpdateProfile_ChangesNameAndEmitsEvent(t *testing.T) {
	t.Parallel()

	p := newPerson(t)
	_ = p.PullEvents() // drain CreatedEvent

	if err := p.UpdateProfile("Alice", "Sharma-Khan", testNow); err != nil {
		t.Fatalf("UpdateProfile: %v", err)
	}
	if p.FirstName() != "Alice" {
		t.Errorf("FirstName = %q, want Alice", p.FirstName())
	}
	if p.LastName() != "Sharma-Khan" {
		t.Errorf("LastName = %q, want Sharma-Khan", p.LastName())
	}

	events := p.PullEvents()
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	ev, ok := events[0].(person.ProfileUpdatedEvent)
	if !ok {
		t.Fatalf("event[0] = %T, want ProfileUpdatedEvent", events[0])
	}
	if ev.OldFirstName != "A" || ev.OldLastName != "B" {
		t.Errorf("OLD = (%q, %q), want (A, B)", ev.OldFirstName, ev.OldLastName)
	}
	if ev.NewFirstName != "Alice" || ev.NewLastName != "Sharma-Khan" {
		t.Errorf("NEW = (%q, %q), want (Alice, Sharma-Khan)", ev.NewFirstName, ev.NewLastName)
	}
}

func TestUpdateProfile_NoOp_WhenNamesUnchanged(t *testing.T) {
	t.Parallel()
	p := newPerson(t)
	_ = p.PullEvents()

	if err := p.UpdateProfile("A", "B", testNow); err != nil {
		t.Fatalf("UpdateProfile no-op: %v", err)
	}
	if got := p.PullEvents(); len(got) != 0 {
		t.Errorf("expected 0 events on no-op update, got %d", len(got))
	}
}

func TestUpdateProfile_RejectsEmptyAndOverlong(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		firstName string
		lastName  string
	}{
		{"empty first", "", "B"},
		{"empty last", "A", ""},
		{"whitespace first", "   ", "B"},
		{"whitespace last", "A", "  "},
		// 101 chars > nameMaxLen (100)
		{"first too long", string(make([]byte, 101)), "B"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newPerson(t)
			err := p.UpdateProfile(tc.firstName, tc.lastName, testNow)
			if err == nil {
				t.Fatal("expected validation error")
			}
			if !errors.Is(err, person.ErrInvalid) {
				t.Errorf("expected errors.Is(_, ErrInvalid), got %v", err)
			}
		})
	}
}

// ----- ResetPasswordByAdmin (ADR 0078) ---------------------------------------

func TestResetPasswordByAdmin_ReplacesTheHashRotatesTheStampAndForcesAChange(t *testing.T) {
	t.Parallel()
	p := newPerson(t)
	p.MarkPasswordChanged()
	_ = p.PullEvents()
	stamp, admin := p.SecurityStamp(), newID(t)

	newHash, _ := person.NewPasswordHash("$argon2id$v=19$m=19456,t=2,p=1$bmV3c2FsdG5ld3NhbHQ$bmV3aGFzaG5ld2hhc2huZXc")
	if err := p.ResetPasswordByAdmin(newHash, admin, testNow.Add(24*time.Hour), testNow); err != nil {
		t.Fatalf("ResetPasswordByAdmin: %v", err)
	}
	if !p.TemporaryPasswordExpiresAt().Equal(testNow.Add(24 * time.Hour)) {
		t.Errorf("TemporaryPasswordExpiresAt = %v, want the given expiry", p.TemporaryPasswordExpiresAt())
	}
	if p.PasswordHash() != newHash {
		t.Error("the temporary password's hash is not stored")
	}
	if p.SecurityStamp().Equal(stamp) {
		t.Error("SecurityStamp did not rotate")
	}
	if !p.MustChangePassword() {
		t.Error("must_change_password is not set: the temporary password would stay usable")
	}
	events := p.PullEvents()
	if len(events) != 2 {
		t.Fatalf("events: %d, want the audit and the password change", len(events))
	}
	audit, ok := events[0].(person.PasswordResetByAdminEvent)
	if !ok || audit.By != admin || audit.PersonID != p.ID() {
		t.Errorf("event[0] = %#v, want PasswordResetByAdminEvent by the admin", events[0])
	}
	if _, ok := events[1].(person.PasswordChangedEvent); !ok {
		t.Errorf("event[1] = %T, want PasswordChangedEvent", events[1])
	}
}

func TestResetPasswordByAdmin_Refusals(t *testing.T) {
	t.Parallel()
	newHash, _ := person.NewPasswordHash("$argon2id$v=19$m=19456,t=2,p=1$bmV3c2FsdG5ld3NhbHQ$bmV3aGFzaG5ld2hhc2huZXc")
	p := newPerson(t)
	for name, try := range map[string]func() error{
		"zero hash": func() error {
			return p.ResetPasswordByAdmin(person.PasswordHash{}, newID(t), testNow.Add(time.Hour), testNow)
		},
		"no author":   func() error { return p.ResetPasswordByAdmin(newHash, "", testNow.Add(time.Hour), testNow) },
		"on yourself": func() error { return p.ResetPasswordByAdmin(newHash, p.ID(), testNow.Add(time.Hour), testNow) },
		"no lifetime": func() error { return p.ResetPasswordByAdmin(newHash, newID(t), testNow, testNow) },
	} {
		if err := try(); !errors.Is(err, person.ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	if evs := p.PullEvents(); len(evs) != 1 { // the CreatedEvent only
		t.Errorf("a refused reset recorded events: %d", len(evs))
	}
}

// ACR-I3: the lock guarded the old password, which is gone: a reset clears it, so the member
// signs in with the temporary password at once.
func TestResetPasswordByAdmin_ClearsTheLoginLockout(t *testing.T) {
	t.Parallel()
	p := newPerson(t)
	for range person.MaxFailedLogins {
		p.RegisterFailedLogin(testNow)
	}
	if !p.IsLocked(testNow) {
		t.Fatal("precondition: the person is locked")
	}
	_ = p.PullEvents()
	newHash, _ := person.NewPasswordHash("$argon2id$v=19$m=19456,t=2,p=1$bmV3c2FsdG5ld3NhbHQ$bmV3aGFzaG5ld2hhc2huZXc")
	if err := p.ResetPasswordByAdmin(newHash, newID(t), testNow.Add(time.Hour), testNow); err != nil {
		t.Fatalf("ResetPasswordByAdmin: %v", err)
	}
	if p.IsLocked(testNow) || p.FailedLoginCount() != 0 || !p.LastFailedLoginAt().IsZero() {
		t.Errorf("lockout not cleared: locked=%v count=%d last=%v", p.IsLocked(testNow), p.FailedLoginCount(), p.LastFailedLoginAt())
	}
	var unlocked bool
	for _, e := range p.PullEvents() {
		_, ok := e.(person.AccountUnlockedEvent)
		unlocked = unlocked || ok
	}
	if !unlocked {
		t.Error("AccountUnlockedEvent not recorded")
	}
}

// ----- IssueInitialPassword (re-review RR-C1) -----------------------------------

// A returning person's credential is the joining company's: the admin's initial password
// replaces whatever they had (their own, another company's temporary one), as a must-change
// temporary password with a lifetime; the stamp rotates and the lockout ends. The audit event
// names the company and who issued it, never the value.
func TestIssueInitialPassword_ReplacesTheCredentialWithTheJoiningCompanysTemporaryOne(t *testing.T) {
	t.Parallel()
	p := newPerson(t)
	for range person.MaxFailedLogins {
		p.RegisterFailedLogin(testNow)
	}
	p.MarkPasswordChanged()
	_ = p.PullEvents()
	stamp, admin := p.SecurityStamp(), newID(t)
	newHash, _ := person.NewPasswordHash("$argon2id$v=19$m=19456,t=2,p=1$bmV3c2FsdG5ld3NhbHQ$bmV3aGFzaG5ld2hhc2huZXc")
	expires := testNow.Add(24 * time.Hour)
	issue := person.InitialPasswordIssue{TenantID: "tenant-c", MembershipID: "membership-c", By: admin}

	if err := p.IssueInitialPassword(newHash, issue, expires, testNow); err != nil {
		t.Fatalf("IssueInitialPassword: %v", err)
	}
	if p.PasswordHash() != newHash || !p.MustChangePassword() || !p.TemporaryPasswordExpiresAt().Equal(expires) {
		t.Fatalf("credential: replaced %v, must change %v, expires %v", p.PasswordHash() == newHash, p.MustChangePassword(), p.TemporaryPasswordExpiresAt())
	}
	if p.SecurityStamp().Equal(stamp) {
		t.Error("SecurityStamp did not rotate")
	}
	if p.IsLocked(testNow) || p.FailedLoginCount() != 0 {
		t.Error("the lockout of the replaced password stayed")
	}
	var issued, changed bool
	for _, e := range p.PullEvents() {
		switch ev := e.(type) {
		case person.InitialPasswordIssuedEvent:
			issued = ev.PersonID == p.ID() && ev.TenantID == "tenant-c" && ev.MembershipID == "membership-c" && ev.By == admin && ev.At.Equal(testNow)
		case person.PasswordChangedEvent:
			changed = true
		}
	}
	if !issued || !changed {
		t.Errorf("events: issued %v, password changed %v", issued, changed)
	}

	// No person behind the call (an onboarding through the command alone): still issued.
	q := newPerson(t)
	if err := q.IssueInitialPassword(newHash, person.InitialPasswordIssue{TenantID: "tenant-d", MembershipID: "membership-d"}, expires, testNow); err != nil {
		t.Fatalf("without an issuer: %v", err)
	}
}

func TestIssueInitialPassword_Refusals(t *testing.T) {
	t.Parallel()
	newHash, _ := person.NewPasswordHash("$argon2id$v=19$m=19456,t=2,p=1$bmV3c2FsdG5ld3NhbHQ$bmV3aGFzaG5ld2hhc2huZXc")
	p := newPerson(t)
	ok := person.InitialPasswordIssue{TenantID: "tenant-c", MembershipID: "membership-c", By: newID(t)}
	for name, try := range map[string]func() error{
		"zero hash": func() error {
			return p.IssueInitialPassword(person.PasswordHash{}, ok, testNow.Add(time.Hour), testNow)
		},
		"no company": func() error {
			return p.IssueInitialPassword(newHash, person.InitialPasswordIssue{MembershipID: "m"}, testNow.Add(time.Hour), testNow)
		},
		"no membership": func() error {
			return p.IssueInitialPassword(newHash, person.InitialPasswordIssue{TenantID: "t"}, testNow.Add(time.Hour), testNow)
		},
		"by yourself": func() error {
			return p.IssueInitialPassword(newHash, person.InitialPasswordIssue{TenantID: "t", MembershipID: "m", By: p.ID()}, testNow.Add(time.Hour), testNow)
		},
		"no lifetime": func() error { return p.IssueInitialPassword(newHash, ok, testNow, testNow) },
	} {
		if err := try(); !errors.Is(err, person.ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	if evs := p.PullEvents(); len(evs) != 1 { // the CreatedEvent only
		t.Errorf("a refused issue recorded events: %d", len(evs))
	}
}

// ACR-C2: the temporary password lives until its expiry, a change of password ends it, and a
// leaver's is ended at once.
func TestTemporaryPassword_Lifetime(t *testing.T) {
	t.Parallel()
	newHash, _ := person.NewPasswordHash("$argon2id$v=19$m=19456,t=2,p=1$bmV3c2FsdG5ld3NhbHQ$bmV3aGFzaG5ld2hhc2huZXc")
	expires := testNow.Add(24 * time.Hour)

	p := newPerson(t)
	if p.TemporaryPasswordExpired(testNow) || p.ExpireTemporaryPassword(testNow) {
		t.Error("a person with their own password has no temporary one to expire")
	}
	if err := p.ResetPasswordByAdmin(newHash, newID(t), expires, testNow); err != nil {
		t.Fatal(err)
	}
	if p.TemporaryPasswordExpired(expires.Add(-time.Second)) {
		t.Error("expired before its time")
	}
	if !p.TemporaryPasswordExpired(expires) {
		t.Error("not expired at its expiry")
	}

	changed := newPerson(t)
	if err := changed.ResetPasswordByAdmin(newHash, newID(t), expires, testNow); err != nil {
		t.Fatal(err)
	}
	if err := changed.ChangePassword(newHash, testNow.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if !changed.TemporaryPasswordExpiresAt().IsZero() || changed.TemporaryPasswordExpired(expires.Add(time.Hour)) {
		t.Error("a changed password still carries the temporary expiry")
	}

	leaver := newPerson(t)
	if err := leaver.ResetPasswordByAdmin(newHash, newID(t), expires, testNow); err != nil {
		t.Fatal(err)
	}
	at := testNow.Add(time.Hour)
	if !leaver.ExpireTemporaryPassword(at) {
		t.Error("ExpireTemporaryPassword: a pending temporary password was not ended")
	}
	if !leaver.TemporaryPasswordExpired(at) {
		t.Error("an ended temporary password still signs in")
	}
	if leaver.ExpireTemporaryPassword(at.Add(time.Minute)) {
		t.Error("ExpireTemporaryPassword twice: the second must change nothing")
	}
}

// ----- ChangeEmail (ADR 0078) -------------------------------------------------

func TestChangeEmail_ReplacesTheEmailRotatesTheStampAndRecordsHow(t *testing.T) {
	t.Parallel()
	p := newPerson(t)
	_ = p.PullEvents()
	stamp, old, admin := p.SecurityStamp(), p.Email(), newID(t)
	how := person.EmailChange{By: admin, RequestID: "req-1", NotifyTenantID: "t-1", NotifyMembershipID: "m-1"}

	if err := p.ChangeEmail(mustEmail(t, "rotated@b.io"), how, testNow); err != nil {
		t.Fatalf("ChangeEmail: %v", err)
	}
	if p.Email().String() != "rotated@b.io" {
		t.Errorf("Email = %q", p.Email())
	}
	if p.SecurityStamp().Equal(stamp) {
		t.Error("SecurityStamp did not rotate")
	}
	events := p.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events: %d, want 1", len(events))
	}
	ev, ok := events[0].(person.EmailChangedEvent)
	if !ok {
		t.Fatalf("event[0] = %T, want EmailChangedEvent", events[0])
	}
	if ev.OldEmail != old || ev.NewEmail.String() != "rotated@b.io" || ev.By != admin ||
		ev.RequestID != "req-1" || ev.NotifyTenantID != "t-1" || ev.NotifyMembershipID != "m-1" {
		t.Errorf("event = %#v", ev)
	}
}

func TestChangeEmail_Refusals(t *testing.T) {
	t.Parallel()
	p := newPerson(t)
	by := person.EmailChange{By: newID(t)}
	if err := p.ChangeEmail(p.Email(), by, testNow); !errors.Is(err, person.ErrSameEmail) {
		t.Errorf("same email: err = %v, want ErrSameEmail", err)
	}
	if err := p.ChangeEmail(email.Address{}, by, testNow); !errors.Is(err, person.ErrInvalid) {
		t.Errorf("zero email: err = %v, want ErrInvalid", err)
	}
	if err := p.ChangeEmail(mustEmail(t, "new@b.io"), person.EmailChange{}, testNow); !errors.Is(err, person.ErrInvalid) {
		t.Errorf("no author: err = %v, want ErrInvalid", err)
	}
	if err := p.ChangeEmail(mustEmail(t, "new@b.io"), person.EmailChange{By: p.ID()}, testNow); !errors.Is(err, person.ErrInvalid) {
		t.Errorf("on yourself: err = %v, want ErrInvalid", err)
	}
	if evs := p.PullEvents(); len(evs) != 1 { // the CreatedEvent only
		t.Errorf("a refused change recorded events: %d", len(evs))
	}
}

// ----- GloballySuspend ------------------------------------------------------

func TestGloballySuspend_FlipsFlagAndRotatesStamp(t *testing.T) {
	t.Parallel()

	p := newPerson(t)
	_ = p.PullEvents()
	originalStamp := p.SecurityStamp()

	if err := p.GloballySuspend("compliance-violation-PCI-DSS", testNow); err != nil {
		t.Fatalf("GloballySuspend: %v", err)
	}
	if !p.IsGloballySuspended() {
		t.Error("IsGloballySuspended() = false after suspend")
	}
	if p.GlobalSuspensionReason() != "compliance-violation-PCI-DSS" {
		t.Errorf("Reason = %q", p.GlobalSuspensionReason())
	}
	if p.GloballySuspendedAt().IsZero() {
		t.Error("GloballySuspendedAt is zero")
	}
	if p.SecurityStamp().Equal(originalStamp) {
		t.Error("SecurityStamp did not rotate on global suspend")
	}

	events := p.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events: %d", len(events))
	}
	ev, ok := events[0].(person.GloballySuspendedEvent)
	if !ok {
		t.Fatalf("event[0] = %T, want GloballySuspendedEvent", events[0])
	}
	if ev.Reason != "compliance-violation-PCI-DSS" {
		t.Errorf("event Reason = %q", ev.Reason)
	}
}

func TestGloballySuspend_RequiresReason(t *testing.T) {
	t.Parallel()
	p := newPerson(t)
	for _, raw := range []string{"", "   ", "\t"} {
		if err := p.GloballySuspend(raw, testNow); !errors.Is(err, person.ErrInvalid) {
			t.Errorf("GloballySuspend(%q): expected ErrInvalid, got %v", raw, err)
		}
	}
}

func TestGloballySuspend_IdempotentOnSameReason(t *testing.T) {
	t.Parallel()
	p := newPerson(t)
	_ = p.GloballySuspend("fraud", testNow) // arch-test:ignore-err - test fixture setup
	_ = p.PullEvents()
	if err := p.GloballySuspend("fraud", testNow); err != nil {
		t.Errorf("idempotent same reason: %v", err)
	}
	if got := p.PullEvents(); len(got) != 0 {
		t.Errorf("expected 0 events on idempotent re-suspend, got %d", len(got))
	}
}

func TestGloballySuspend_RejectedOnDifferentReason(t *testing.T) {
	t.Parallel()
	p := newPerson(t)
	_ = p.GloballySuspend("fraud", testNow) // arch-test:ignore-err - test fixture setup
	err := p.GloballySuspend("compliance", testNow)
	if !errors.Is(err, person.ErrInvalid) {
		t.Errorf("expected ErrInvalid on conflicting reason, got %v", err)
	}
}

func TestLiftGlobalSuspension_ClearsFlagAndEmitsEvent(t *testing.T) {
	t.Parallel()
	p := newPerson(t)
	_ = p.GloballySuspend("temporary-investigation", testNow) // arch-test:ignore-err - test fixture setup
	_ = p.PullEvents()

	if err := p.LiftGlobalSuspension(testNow); err != nil {
		t.Fatalf("LiftGlobalSuspension: %v", err)
	}
	if p.IsGloballySuspended() {
		t.Error("still IsGloballySuspended after lift")
	}
	if p.GlobalSuspensionReason() != "" {
		t.Errorf("reason not cleared: %q", p.GlobalSuspensionReason())
	}
	if !p.GloballySuspendedAt().IsZero() {
		t.Error("GloballySuspendedAt not cleared")
	}

	events := p.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events: %d", len(events))
	}
	if _, ok := events[0].(person.GlobalSuspensionLiftedEvent); !ok {
		t.Errorf("event[0] = %T, want GlobalSuspensionLiftedEvent", events[0])
	}
}

func TestLiftGlobalSuspension_NoOp_WhenNotSuspended(t *testing.T) {
	t.Parallel()
	p := newPerson(t)
	_ = p.PullEvents()
	if err := p.LiftGlobalSuspension(testNow); err != nil {
		t.Fatalf("Lift on not-suspended: %v", err)
	}
	if got := p.PullEvents(); len(got) != 0 {
		t.Errorf("expected 0 events on no-op lift, got %d", len(got))
	}
}

// ----- Re-hydration --------------------------------------------------------

func TestUnmarshalFromDB_DoesNotEmitEvents(t *testing.T) {
	t.Parallel()
	stamp := person.NewSecurityStamp()
	p := person.UnmarshalFromDB(person.Snapshot{
		ID:            person.ID(ids.NewV7().String()),
		Email:         mustEmail(t, "a@b.io"),
		FirstName:     "A",
		LastName:      "B",
		PasswordHash:  mustHash(t),
		SecurityStamp: stamp,
		IsActive:      true,
		CreatedAt:     time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
	})
	if p == nil {
		t.Fatal("UnmarshalFromDB returned nil")
	}
	if !p.SecurityStamp().Equal(stamp) {
		t.Error("SecurityStamp not preserved")
	}
	if got := p.PullEvents(); len(got) != 0 {
		t.Errorf("re-hydration emitted %d events, want 0", len(got))
	}
}

// ----- Helpers -------------------------------------------------------------

func newPerson(t *testing.T) *person.Person {
	t.Helper()
	p, err := person.New(newID(t), mustEmail(t, "a@b.io"), "A", "B", mustHash(t), testNow)
	if err != nil {
		t.Fatalf("newPerson: %v", err)
	}
	return p
}

// ----- RotateSecurityStamp --------------------------------------------------

func TestRotateSecurityStamp_RotatesStampAndEmitsOneEventWithoutTouchingCredentials(t *testing.T) {
	t.Parallel()
	p := newPerson(t)
	_ = p.PullEvents()
	stamp, hash := p.SecurityStamp(), p.PasswordHash()

	if err := p.RotateSecurityStamp("role_revoked", testNow); err != nil {
		t.Fatalf("RotateSecurityStamp: %v", err)
	}
	if p.SecurityStamp().Equal(stamp) {
		t.Fatal("SecurityStamp did not rotate")
	}
	if p.PasswordHash().String() != hash.String() {
		t.Error("the password hash changed")
	}
	events := p.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	ev, ok := events[0].(person.SecurityStampRotatedEvent)
	if !ok || ev.Reason != "role_revoked" || ev.PersonID != p.ID() {
		t.Errorf("event = %#v, want SecurityStampRotatedEvent{role_revoked}", events[0])
	}
}

func TestRotateSecurityStamp_ReasonIsRequiredAndNothingChangesWithout(t *testing.T) {
	t.Parallel()
	p := newPerson(t)
	_ = p.PullEvents()
	stamp := p.SecurityStamp()
	for _, reason := range []string{"", "   ", "\t\n"} {
		if err := p.RotateSecurityStamp(reason, testNow); !errors.Is(err, person.ErrInvalid) {
			t.Errorf("reason %q: err = %v, want ErrInvalid", reason, err)
		}
	}
	if !p.SecurityStamp().Equal(stamp) || len(p.PullEvents()) != 0 {
		t.Error("a refused rotation changed the stamp or recorded an event")
	}
}

func TestRotateSecurityStamp_EveryCallRotatesAgain(t *testing.T) {
	t.Parallel()
	p := newPerson(t)
	if err := p.RotateSecurityStamp("role_assigned", testNow); err != nil {
		t.Fatalf("first rotation: %v", err)
	}
	first := p.SecurityStamp()
	if err := p.RotateSecurityStamp("role_assigned", testNow); err != nil {
		t.Fatalf("second rotation: %v", err)
	}
	if p.SecurityStamp().Equal(first) {
		t.Error("a second rotation kept the first stamp")
	}
}

// ----- MaySignIn (fix round 13, item 1) ---------------------------------------

func TestMaySignIn_IsTheOnePredicate(t *testing.T) {
	t.Parallel()
	hash := mustHash(t)
	snap := func(mutate func(*person.Snapshot)) *person.Person {
		s := person.Snapshot{ID: newID(t), Email: mustEmail(t, "mx@example.test"), FirstName: "M", LastName: "X", PasswordHash: hash, IsActive: true, CreatedAt: testNow}
		mutate(&s)
		return person.UnmarshalFromDB(s)
	}
	for name, tc := range map[string]struct {
		mutate func(*person.Snapshot)
		want   bool
	}{
		"active":                       {func(*person.Snapshot) {}, true},
		"deactivated":                  {func(s *person.Snapshot) { s.IsActive = false }, false},
		"globally suspended":           {func(s *person.Snapshot) { s.IsGloballySuspended = true }, false},
		"suspended and deactivated":    {func(s *person.Snapshot) { s.IsGloballySuspended, s.IsActive = true, false }, false},
		"every terminal state at once": {func(s *person.Snapshot) { s.IsGloballySuspended, s.IsActive = true, false }, false},
	} {
		if got := snap(tc.mutate).MaySignIn(); got != tc.want {
			t.Errorf("%s: MaySignIn() = %v, want %v", name, got, tc.want)
		}
	}
	// The aggregate's own transitions land on the predicate.
	p := snap(func(*person.Snapshot) {})
	if err := p.GloballySuspend("fraud", testNow); err != nil || p.MaySignIn() {
		t.Fatalf("after GloballySuspend: err=%v MaySignIn=%v, want false", err, p.MaySignIn())
	}
	if err := p.LiftGlobalSuspension(testNow); err != nil || !p.MaySignIn() {
		t.Fatalf("after the lift: err=%v MaySignIn=%v, want true", err, p.MaySignIn())
	}
}

func TestGloballySuspend_ReasonsAreStoredTrimmed(t *testing.T) {
	t.Parallel()
	p := newPerson(t)
	_ = p.PullEvents()
	if err := p.GloballySuspend("  fraud review  ", testNow); err != nil {
		t.Fatal(err)
	}
	if p.GlobalSuspensionReason() != "fraud review" {
		t.Errorf("GlobalSuspensionReason = %q, want it trimmed", p.GlobalSuspensionReason())
	}
	if err := p.GloballySuspend("fraud review ", testNow); err != nil {
		t.Errorf("a replay with different padding was refused: %v", err)
	}
	_ = p.PullEvents()
}

// ----- names are trimmed, measured after trimming ---------------------------------

func TestNew_NamesAreTrimmedBeforeTheyAreMeasuredAndStoredTrimmed(t *testing.T) {
	t.Parallel()
	hash := mustHash(t)
	p, err := person.New(newID(t), mustEmail(t, "trim@example.test"), "  Ravi ", "\tKumar  ", hash, testNow)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if p.FirstName() != "Ravi" || p.LastName() != "Kumar" {
		t.Errorf("names = %q %q, want them trimmed", p.FirstName(), p.LastName())
	}
	// 100 characters of name plus padding is within the limit; 101 once trimmed is not
	hundred := strings.Repeat("a", 100)
	if _, err := person.New(newID(t), mustEmail(t, "t2@example.test"), "  "+hundred+"  ", "K", hash, testNow); err != nil {
		t.Errorf("100 characters padded with spaces was refused: %v", err)
	}
	if _, err := person.New(newID(t), mustEmail(t, "t3@example.test"), hundred+"a", "K", hash, testNow); err == nil {
		t.Error("101 characters was accepted")
	}
	if _, err := person.New(newID(t), mustEmail(t, "t4@example.test"), "   ", "K", hash, testNow); err == nil {
		t.Error("a blank first name was accepted")
	}
}

func TestUpdateProfile_NamesAreTrimmedAndAnUnchangedStoredValueStaysAccepted(t *testing.T) {
	t.Parallel()
	hash := mustHash(t)
	// a person stored before names were trimmed
	legacy := person.UnmarshalFromDB(person.Snapshot{ID: newID(t), Email: mustEmail(t, "legacy@example.test"), FirstName: " Ravi ", LastName: "Kumar ", PasswordHash: hash, IsActive: true, CreatedAt: testNow})
	_ = legacy.PullEvents()
	// the form re-sends the stored values untouched: accepted, nothing changes, no event
	if err := legacy.UpdateProfile(" Ravi ", "Kumar ", testNow); err != nil {
		t.Fatalf("re-sending the stored values: %v", err)
	}
	if len(legacy.PullEvents()) != 0 || legacy.FirstName() != " Ravi " {
		t.Errorf("an untouched save changed the person: %q %q", legacy.FirstName(), legacy.LastName())
	}
	// the same names without the padding are the same names: no event either
	if err := legacy.UpdateProfile("Ravi", "Kumar", testNow); err != nil {
		t.Fatal(err)
	}
	if got := legacy.PullEvents(); len(got) != 0 {
		t.Errorf("a re-send that differs only by padding emitted %d events", len(got))
	}
	// a real change is stored trimmed
	if err := legacy.UpdateProfile("  Anil  ", " Kumar", testNow); err != nil {
		t.Fatal(err)
	}
	if legacy.FirstName() != "Anil" || legacy.LastName() != "Kumar" {
		t.Errorf("names = %q %q, want them trimmed", legacy.FirstName(), legacy.LastName())
	}
	ev, ok := legacy.PullEvents()[0].(person.ProfileUpdatedEvent)
	if !ok || ev.NewFirstName != "Anil" || ev.NewLastName != "Kumar" {
		t.Errorf("event = %#v, want the trimmed new names", ev)
	}
}
