package person_test

import (
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/humantext"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"strings"
	"testing"
	"time"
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
	p, err := person.New(id, e, "Alice", "Sharma", testNow)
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
	p, err := person.New(newID(t), mustEmail(t, "alice@example.com"), "Alice", "Sharma", testNow)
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
	p, err := person.New(id, mustEmail(t, "a@b.io"), "A", "B", testNow)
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
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := person.New(tc.id, tc.email, tc.firstName, tc.lastName, testNow)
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

// ----- ChangeEmail (ADR 0078) -------------------------------------------------

func TestChangeEmail_ReplacesTheEmailAndRecordsHow(t *testing.T) {
	t.Parallel()
	p := newPerson(t)
	_ = p.PullEvents()
	old, admin := p.Email(), newID(t)
	how := person.EmailChange{By: admin, RequestID: "req-1", NotifyTenantID: "t-1", NotifyMembershipID: "m-1"}

	if err := p.ChangeEmail(mustEmail(t, "rotated@b.io"), how, testNow); err != nil {
		t.Fatalf("ChangeEmail: %v", err)
	}
	if p.Email().String() != "rotated@b.io" {
		t.Errorf("Email = %q", p.Email())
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

func TestGloballySuspend_FlipsFlagAndEndsSigningIn(t *testing.T) {
	t.Parallel()

	p := newPerson(t)
	_ = p.PullEvents()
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
	if p.MaySignIn() {
		t.Error("MaySignIn() = true after a global suspension: the session guard would keep its tokens")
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
	p := person.UnmarshalFromDB(person.Snapshot{
		ID:        person.ID(ids.NewV7().String()),
		Email:     mustEmail(t, "a@b.io"),
		FirstName: "A",
		LastName:  "B",
		IsActive:  true,
		CreatedAt: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
	})
	if p == nil {
		t.Fatal("UnmarshalFromDB returned nil")
	}
	if got := p.PullEvents(); len(got) != 0 {
		t.Errorf("re-hydration emitted %d events, want 0", len(got))
	}
}

// ----- Helpers -------------------------------------------------------------

func newPerson(t *testing.T) *person.Person {
	t.Helper()
	p, err := person.New(newID(t), mustEmail(t, "a@b.io"), "A", "B", testNow)
	if err != nil {
		t.Fatalf("newPerson: %v", err)
	}
	return p
}

// ----- MaySignIn (fix round 13, item 1) ---------------------------------------

func TestMaySignIn_IsTheOnePredicate(t *testing.T) {
	t.Parallel()
	snap := func(mutate func(*person.Snapshot)) *person.Person {
		s := person.Snapshot{ID: newID(t), Email: mustEmail(t, "mx@example.test"), FirstName: "M", LastName: "X", IsActive: true, CreatedAt: testNow}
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
	p, err := person.New(newID(t), mustEmail(t, "trim@example.test"), "  Ravi ", "\tKumar  ", testNow)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if p.FirstName() != "Ravi" || p.LastName() != "Kumar" {
		t.Errorf("names = %q %q, want them trimmed", p.FirstName(), p.LastName())
	}
	// 100 characters of name plus padding is within the limit; 101 once trimmed is not
	hundred := strings.Repeat("a", 100)
	if _, err := person.New(newID(t), mustEmail(t, "t2@example.test"), "  "+hundred+"  ", "K", testNow); err != nil {
		t.Errorf("100 characters padded with spaces was refused: %v", err)
	}
	if _, err := person.New(newID(t), mustEmail(t, "t3@example.test"), hundred+"a", "K", testNow); err == nil {
		t.Error("101 characters was accepted")
	}
	if _, err := person.New(newID(t), mustEmail(t, "t4@example.test"), "   ", "K", testNow); err == nil {
		t.Error("a blank first name was accepted")
	}
}

func TestUpdateProfile_NamesAreTrimmedAndAnUnchangedStoredValueStaysAccepted(t *testing.T) {
	t.Parallel()
	// a person stored before names were trimmed
	legacy := person.UnmarshalFromDB(person.Snapshot{ID: newID(t), Email: mustEmail(t, "legacy@example.test"), FirstName: " Ravi ", LastName: "Kumar ", IsActive: true, CreatedAt: testNow})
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

// An imported person raises no event of their own (the import
// emits one event per chunk), and keep the same name and email rules as New.
func TestNewAwaitingActivation_NoCredential(t *testing.T) {
	t.Parallel()
	e := mustEmail(t, "imported@example.com")
	p, err := person.NewAwaitingActivation(newID(t), e, "  Asha ", " Verma  ", testNow)
	if err != nil {
		t.Fatalf("NewAwaitingActivation: %v", err)
	}
	if !p.MaySignIn() {
		t.Error("MaySignIn() = false, want true: the credential is the membership's login (ADR 0079 amendment)")
	}
	if !p.IsActive() {
		t.Error("IsActive() = false, want true (an imported member is an eligible manager before activation, pre-flight F16)")
	}
	if evs := p.PullEvents(); len(evs) != 0 {
		t.Errorf("PullEvents() = %v, want none", evs)
	}
	if p.FirstName() != "Asha" || p.LastName() != "Verma" {
		t.Errorf("names = %q %q, want trimmed Asha Verma", p.FirstName(), p.LastName())
	}
	if p.Email() != e || !p.CreatedAt().Equal(testNow) {
		t.Errorf("email %v, created %v: want the email and the creation instant", p.Email(), p.CreatedAt())
	}

	for name, build := range map[string]func() error{
		"blank first name": func() error {
			_, err := person.NewAwaitingActivation(newID(t), e, "  ", "Verma", testNow)
			return err
		},
		"blank last name": func() error {
			_, err := person.NewAwaitingActivation(newID(t), e, "Asha", "", testNow)
			return err
		},
		"no id": func() error {
			_, err := person.NewAwaitingActivation("", e, "Asha", "Verma", testNow)
			return err
		},
	} {
		if err := build(); !errors.Is(err, person.ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
}

// The columns check length() <= 100, which counts characters; so does the domain.
func TestPersonNames_AreCountedInCharacters(t *testing.T) {
	t.Parallel()
	ok, over := strings.Repeat("अ", 100), strings.Repeat("अ", 101)
	p, err := person.New(newID(t), mustEmail(t, "hindi@example.test"), ok, ok, testNow)
	if err != nil {
		t.Fatalf("100 characters (300 bytes) refused on create: %v", err)
	}
	if _, err := person.New(newID(t), mustEmail(t, "h2@example.test"), over, "K", testNow); !errors.Is(err, person.ErrInvalid) {
		t.Errorf("create with a 101-character first name: err = %v", err)
	}
	if _, err := person.New(newID(t), mustEmail(t, "h3@example.test"), "K", over, testNow); !errors.Is(err, person.ErrInvalid) {
		t.Errorf("create with a 101-character last name: err = %v", err)
	}
	if err := p.UpdateProfile(ok, ok, testNow); err != nil {
		t.Fatalf("100 characters refused on update: %v", err)
	}
	if err := p.UpdateProfile(over, ok, testNow); !errors.Is(err, person.ErrInvalid) {
		t.Errorf("update with a 101-character first name: err = %v", err)
	}
	if err := p.UpdateProfile(ok, over, testNow); !errors.Is(err, person.ErrInvalid) {
		t.Errorf("update with a 101-character last name: err = %v", err)
	}
}

// An unchanged stored name is not measured again; a changed one still over the cap is refused.
func TestUpdateProfile_OnlyAChangedOverlongNameIsRefused(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("n", 150)
	fresh := func() *person.Person {
		return person.UnmarshalFromDB(person.Snapshot{ID: newID(t), Email: mustEmail(t, "long@example.test"), FirstName: long, LastName: long, IsActive: true, CreatedAt: testNow})
	}
	p := fresh()
	if err := p.UpdateProfile(long, long, testNow); err != nil {
		t.Fatalf("re-sending the stored over-long names: %v", err)
	}
	p = fresh()
	if err := p.UpdateProfile(long, "Kumar", testNow); err != nil {
		t.Fatalf("changing only the last name beside an over-long first name: %v", err)
	}
	p = fresh()
	if err := p.UpdateProfile("Ravi", long, testNow); err != nil {
		t.Fatalf("changing only the first name beside an over-long last name: %v", err)
	}
	for name, args := range map[string][2]string{"first": {long + "x", "Kumar"}, "last": {"Ravi", long + "x"}} {
		err := fresh().UpdateProfile(args[0], args[1], testNow)
		var he *humantext.Error
		if !errors.Is(err, person.ErrInvalid) || !errors.As(err, &he) || he.WireCode() != "too_long" {
			t.Errorf("a changed over-long %s name: err = %v, want too_long", name, err)
		}
	}
}

var rlo = string(rune(0x202e))

var rloName = "Amit" + rlo + "Rao"

func requireInvalidCharacters(t *testing.T, err error, field string) {
	t.Helper()
	var he *humantext.Error
	if !errors.Is(err, person.ErrInvalid) || !errors.As(err, &he) || he.Field != field {
		t.Fatalf("err = %v, want person.ErrInvalid + humantext.Error for %q", err, field)
	}
}

func TestNew_RefusesNamesWithDirectionOverrideOrControlCharacters(t *testing.T) {
	t.Parallel()
	_, err := person.New(newID(t), mustEmail(t, "a@b.io"), rloName, "B", testNow)
	requireInvalidCharacters(t, err, "first_name")
	_, err = person.New(newID(t), mustEmail(t, "a@b.io"), "A", "B\x00", testNow)
	requireInvalidCharacters(t, err, "last_name")
}

func TestUpdateProfile_RefusesAChangedNameButAcceptsAnUnchangedLegacyOne(t *testing.T) {
	t.Parallel()
	p := person.UnmarshalFromDB(person.Snapshot{ID: newID(t), Email: mustEmail(t, "a@b.io"), FirstName: rloName, LastName: "Rao", IsActive: true, CreatedAt: testNow})

	if err := p.UpdateProfile(rloName, "Rao", testNow); err != nil {
		t.Fatalf("unchanged legacy first name must be accepted: %v", err)
	}
	requireInvalidCharacters(t, p.UpdateProfile(rloName+"x", "Rao", testNow), "first_name")
	requireInvalidCharacters(t, p.UpdateProfile(rloName, "Rao"+string(rune(0x200b)), testNow), "last_name")
	if p.FirstName() != rloName || p.LastName() != "Rao" {
		t.Fatal("a refused update must change nothing")
	}
}

func TestSuspend_RefuseReasonsWithControlCharacters(t *testing.T) {
	t.Parallel()
	requireInvalidCharacters(t, newPerson(t).GloballySuspend("fraud"+rlo+"claim", testNow), "reason")
}
