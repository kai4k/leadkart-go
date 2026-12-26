package command_test

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login/logintest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa/mfatest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// shareOrder records the order login rows are share-locked in.
type shareOrder struct {
	*logintest.FakeRepository
	locked *[]memberid.ID
}

func (r shareOrder) GetByIDForShare(ctx context.Context, id memberid.ID) (*login.Login, error) {
	*r.locked = append(*r.locked, id)
	return r.FakeRepository.GetByIDForShare(ctx, id)
}

// Review F7 fix wave 1, N1: a session transaction takes its login rows in membership order, the order a
// registration of failed passwords locks them in, so the two never deadlock.
func TestSessionSteps_LockLoginsInMembershipOrder(t *testing.T) {
	t.Parallel()
	watch := func(w *twoCompanies) *[]memberid.ID {
		locked := new([]memberid.ID)
		w.rig.handler = w.rig.handler.WithLoginsForTest(shareOrder{w.rig.logins, locked})
		return locked
	}
	want := func(t *testing.T, w twoCompanies, locked []memberid.ID) {
		t.Helper()
		sorted := []memberid.ID{w.mA.ID(), w.mB.ID()}
		slices.Sort(sorted)
		if len(locked) < 2 || !slices.Equal(locked[:2], sorted) {
			t.Fatalf("login rows locked in order %v, want %v first", locked, sorted)
		}
	}

	t.Run("a mixed one-step sign-in", func(t *testing.T) {
		t.Parallel()
		for range 8 { // the attempts are a map: repeat so an unsorted walk cannot pass by luck
			w := newTwoCompanies(t)
			w.setPassword(t, w.mB, "Other-Company-Pass-2026!")
			locked := watch(&w)
			if _, err := w.login(t, choicePassword); err != nil {
				t.Fatalf("login: %v", err)
			}
			want(t, w, *locked)
		}
	})
	t.Run("the company choice", func(t *testing.T) {
		t.Parallel()
		w := newTwoCompanies(t)
		locked := watch(&w)
		choice := w.choice(t)
		higher := max(w.mA.ID(), w.mB.ID())
		*locked = nil
		if _, err := w.chooser().Handle(t.Context(), command.ChooseCompanyCommand{Token: choice.Token, MembershipID: higher, DeviceLabel: "unit"}); err != nil {
			t.Fatalf("choose: %v", err)
		}
		want(t, w, *locked)
	})
	t.Run("the second step", func(t *testing.T) {
		t.Parallel()
		w := newTwoCompanies(t)
		factors, codes := mfatest.NewFakeRepository(), mfatest.NewFakeCodeCounts()
		w.rig.handler = w.rig.handler.WithMfa(command.MfaSettings{
			Log: logOr(nil), Factors: factors, Box: testBox, Events: &sentEvents{}, Attempts: &mfaBudget{allow: 100},
			Codes: codes, Strikes: newFakeStrikes(), NewFactorID: func() mfa.ID { return mfa.ID(ids.NewV7().String()) }, Rand: rand.Reader,
		})
		secret := seedConfirmedFactor(t, factors, w.person.ID().String())
		locked := watch(&w)
		_, err := w.login(t, choicePassword)
		var required *command.MfaRequiredError
		if !errors.As(err, &required) {
			t.Fatalf("login: %v, want mfa_required", err)
		}
		*locked = nil
		_, err = w.rig.handler.NewMfaLogin().Handle(t.Context(), command.MfaLoginCommand{Token: required.Challenge.Token, Code: codeAt(t, secret, testNow)})
		var choose *command.CompanyChoiceRequiredError
		if !errors.As(err, &choose) {
			t.Fatalf("second step: %v, want a company choice", err)
		}
		want(t, w, *locked)
	})
}

// personLockMark stands for the person row in the recorded lock order.
const personLockMark = memberid.ID("person")

type personLockOrder struct {
	person.Repository
	locked *[]memberid.ID
}

func (r personLockOrder) UpdateByID(ctx context.Context, id person.ID, fn func(*person.Person) (bool, error)) error {
	*r.locked = append(*r.locked, personLockMark)
	return r.Repository.UpdateByID(ctx, id, fn)
}

// Review T4-6 M1: two choices racing on one token serialise on the person row, so it is taken
// before anything the choice reads (the adapters prove the row lock itself).
func TestChooseCompany_LocksThePersonFirst(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	locked := new([]memberid.ID)
	w.rig.handler = w.rig.handler.
		WithLoginsForTest(shareOrder{w.rig.logins, locked}).
		WithPersonsForTest(personLockOrder{w.rig.persons, locked})
	choice := w.choice(t)
	*locked = nil

	if _, err := w.chooser().Handle(t.Context(), command.ChooseCompanyCommand{Token: choice.Token, MembershipID: w.mA.ID(), DeviceLabel: "unit"}); err != nil {
		t.Fatalf("choose: %v", err)
	}
	if len(*locked) == 0 || (*locked)[0] != personLockMark {
		t.Fatalf("locked %v, want the person row first", *locked)
	}
}

// Racing sign-ins leave one session only because each takes the person row before it reads anything.
func TestLogin_LocksThePersonFirst(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	w.setPassword(t, w.mB, "Other-Company-Pass-2026!") // one company accepts: the sign-in opens a session
	locked := new([]memberid.ID)
	w.rig.handler = w.rig.handler.
		WithLoginsForTest(shareOrder{w.rig.logins, locked}).
		WithPersonsForTest(personLockOrder{w.rig.persons, locked})

	if _, err := w.login(t, choicePassword); err != nil {
		t.Fatalf("login: %v", err)
	}
	if len(*locked) == 0 || (*locked)[0] != personLockMark {
		t.Fatalf("locked %v, want the person row first", *locked)
	}
}
