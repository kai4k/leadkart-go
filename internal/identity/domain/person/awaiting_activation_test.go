package person_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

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
