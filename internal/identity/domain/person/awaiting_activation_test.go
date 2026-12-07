package person_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// An imported person has no credential until activation issues a temporary password (Plan 2,
// ruling: nullable password_hash). They may not sign in, raise no event of their own (the import
// emits one event per chunk), and keep the same name and email rules as New.
func TestNewAwaitingActivation_NoCredential(t *testing.T) {
	t.Parallel()
	e := mustEmail(t, "imported@example.com")
	p, err := person.NewAwaitingActivation(newID(t), e, "  Asha ", " Verma  ", testNow)
	if err != nil {
		t.Fatalf("NewAwaitingActivation: %v", err)
	}
	if p.HasCredential() {
		t.Error("HasCredential() = true, want false: an imported person has no password")
	}
	if !p.PasswordHash().IsZero() {
		t.Error("PasswordHash() is set, want the zero hash")
	}
	if p.MaySignIn() {
		t.Error("MaySignIn() = true, want false without a credential")
	}
	if !p.IsActive() {
		t.Error("IsActive() = false, want true (an imported member is an eligible manager before activation, pre-flight F16)")
	}
	if p.MustChangePassword() {
		t.Error("MustChangePassword() = true, want false (activation sets it with the temporary password)")
	}
	if evs := p.PullEvents(); len(evs) != 0 {
		t.Errorf("PullEvents() = %v, want none", evs)
	}
	if p.FirstName() != "Asha" || p.LastName() != "Verma" {
		t.Errorf("names = %q %q, want trimmed Asha Verma", p.FirstName(), p.LastName())
	}
	if p.Email() != e || p.SecurityStamp().IsZero() || !p.CreatedAt().Equal(testNow) {
		t.Errorf("email %v, stamp %v, created %v: want the email, a stamp and the creation instant", p.Email(), p.SecurityStamp(), p.CreatedAt())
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

// A person created with a password has a credential.
func TestNew_HasCredential(t *testing.T) {
	t.Parallel()
	p, err := person.New(newID(t), mustEmail(t, "with-password@example.com"), "Alice", "Sharma", mustHash(t), testNow)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if !p.HasCredential() || !p.MaySignIn() {
		t.Errorf("HasCredential() = %v, MaySignIn() = %v, want both true", p.HasCredential(), p.MaySignIn())
	}
}
