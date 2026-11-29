package command_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/passwordpolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken/refreshtokentest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
)

// signedIn stores a person whose current session is current.
func signedIn(t *testing.T, persons *persontest.FakeRepository, id person.ID, current refreshtoken.FamilyID) {
	t.Helper()
	p := person.UnmarshalFromDB(person.Snapshot{ID: id, CurrentSession: person.SessionID(current)})
	if err := persons.Add(t.Context(), p); err != nil {
		t.Fatal(err)
	}
}

func currentOf(t *testing.T, persons *persontest.FakeRepository, id person.ID) person.SessionID {
	t.Helper()
	p, err := persons.GetByID(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return p.CurrentSession()
}

// Review PSR-M3: signing out of the current session ends it in the same transaction
// as the revoke, so the signed-out access token is refused at once; signing out with
// a family that is not the current session (a replaced one) leaves the current alone.
func TestLogout_EndsTheCurrentSessionOnlyWhenItIsThisOne(t *testing.T) {
	t.Parallel()
	fams := refreshtokentest.NewFakeRepository()
	plain, famID := seedLogoutFamily(t, fams)
	fam, err := fams.GetByID(t.Context(), famID)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("the current session", func(t *testing.T) {
		t.Parallel()
		persons := persontest.NewFakeRepository()
		signedIn(t, persons, fam.PersonID(), famID)
		h := command.NewLogoutHandler(fams, persons, fakeUoW{}, func() time.Time { return testNow })
		if err := h.Handle(t.Context(), command.LogoutCommand{RefreshTokenPlain: plain}); err != nil {
			t.Fatal(err)
		}
		if got := currentOf(t, persons, fam.PersonID()); !got.IsZero() {
			t.Fatalf("current session = %q after signing out of it, want none", got)
		}
	})
	t.Run("another session is current", func(t *testing.T) {
		t.Parallel()
		persons := persontest.NewFakeRepository()
		newer := refreshtoken.FamilyID(ids.NewV7().String())
		signedIn(t, persons, fam.PersonID(), newer)
		h := command.NewLogoutHandler(fams, persons, fakeUoW{}, func() time.Time { return testNow })
		if err := h.Handle(t.Context(), command.LogoutCommand{RefreshTokenPlain: plain}); err != nil {
			t.Fatal(err)
		}
		if got := currentOf(t, persons, fam.PersonID()); got != person.SessionID(newer) {
			t.Fatalf("current session = %q, want the newer %q untouched", got, newer)
		}
	})
}

func TestRevokeSession_EndsTheCurrentSessionAndNeverAnotherPersonsFamily(t *testing.T) {
	t.Parallel()
	pid := person.ID("p1")
	repo := newFakeFamilyRepo()
	f := newFamily(t, pid, "device-a")
	_ = repo.Add(t.Context(), f) // arch-test:ignore-err - test fixture setup
	persons := persontest.NewFakeRepository()
	signedIn(t, persons, pid, f.ID())
	h := command.NewRevokeSessionHandler(repo, persons, fakeUoW{}, func() time.Time { return revokeNow })

	if err := h.Handle(t.Context(), command.RevokeSessionCommand{PersonID: "p2", FamilyID: f.ID()}); !errors.Is(err, command.ErrSessionNotFound) {
		t.Fatalf("err = %v, want ErrSessionNotFound", err)
	}
	if currentOf(t, persons, pid) != person.SessionID(f.ID()) || f.IsRevoked() {
		t.Fatal("another person's revoke ended p1's session or revoked the family")
	}

	if err := h.Handle(t.Context(), command.RevokeSessionCommand{PersonID: pid, FamilyID: f.ID()}); err != nil {
		t.Fatal(err)
	}
	if !f.IsRevoked() || !currentOf(t, persons, pid).IsZero() {
		t.Fatal("revoking the current device did not end the current session")
	}
}

func TestRevokeAllSessions_EndsTheCurrentSessionUnlessItIsTheOneKept(t *testing.T) {
	t.Parallel()
	pid := person.ID("p1")
	setup := func(t *testing.T) (*refreshtokentest.FakeRepository, *persontest.FakeRepository, *refreshtoken.Family) {
		t.Helper()
		repo := newFakeFamilyRepo()
		current := newFamily(t, pid, "current-device")
		_ = repo.Add(t.Context(), current) // arch-test:ignore-err - test fixture setup
		persons := persontest.NewFakeRepository()
		signedIn(t, persons, pid, current.ID())
		return repo, persons, current
	}

	t.Run("everything", func(t *testing.T) {
		t.Parallel()
		repo, persons, _ := setup(t)
		h := command.NewRevokeAllSessionsHandler(repo, persons, fakeUoW{}, func() time.Time { return revokeNow })
		if _, err := h.Handle(t.Context(), command.RevokeAllSessionsCommand{PersonID: pid}); err != nil {
			t.Fatal(err)
		}
		if got := currentOf(t, persons, pid); !got.IsZero() {
			t.Fatalf("current session = %q after signing out everywhere, want none", got)
		}
	})
	t.Run("other devices, keeping this one", func(t *testing.T) {
		t.Parallel()
		repo, persons, current := setup(t)
		h := command.NewRevokeAllSessionsHandler(repo, persons, fakeUoW{}, func() time.Time { return revokeNow })
		if _, err := h.Handle(t.Context(), command.RevokeAllSessionsCommand{PersonID: pid, ExceptFamilyID: current.ID()}); err != nil {
			t.Fatal(err)
		}
		if got := currentOf(t, persons, pid); got != person.SessionID(current.ID()) {
			t.Fatalf("current session = %q, want the kept %q", got, current.ID())
		}
	})
}

// Review PSR-M4: a presented token longer than any minted one is refused as unknown
// before it is hashed or looked up.
func TestPresentedTokens_LongerThanAnyMintedOneAreUnknownAndNeverLookedUp(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("A", 129)
	fams := &countingFamilies{FakeRepository: refreshtokentest.NewFakeRepository()}
	logout := command.NewLogoutHandler(fams, persontest.NewFakeRepository(), fakeUoW{}, func() time.Time { return testNow })
	if err := logout.Handle(t.Context(), command.LogoutCommand{RefreshTokenPlain: long}); err != nil {
		t.Fatalf("logout: %v, want the idempotent nil", err)
	}
	if fams.lookups != 0 {
		t.Fatalf("logout looked the over-long token up %d times, want 0", fams.lookups)
	}

	// A lookup would answer errBoom; the refusals below prove none happened.
	rig := newRefreshRig(t)
	rig.families.getByHashErr = errBoom
	if _, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: long}); !errors.Is(err, command.ErrRefreshRejected) {
		t.Fatalf("refresh: %v, want ErrRefreshRejected without a lookup", err)
	}
	persons := &failingPersonsRepo{FakeRepository: persontest.NewFakeRepository(), failGetByTokenHash: true}
	reset := command.NewConfirmPasswordResetHandler(persons, refreshtokentest.NewFakeRepository(), membershiptest.NewFakeRepository(), tenanttest.NewFakeRepository(), fakeUoW{}, passwordpolicy.Noop{}, func() time.Time { return testNow })
	if err := reset.Handle(t.Context(), command.ConfirmPasswordResetCommand{RawToken: long, NewPassword: "Tulip-Fog-2026"}); !errors.Is(err, command.ErrResetTokenInvalid) {
		t.Fatalf("reset: %v, want ErrResetTokenInvalid without a lookup", err)
	}
}

type countingFamilies struct {
	*refreshtokentest.FakeRepository
	lookups int
}

func (c *countingFamilies) GetByTokenHash(ctx context.Context, h refreshtoken.TokenHash) (*refreshtoken.Family, error) {
	c.lookups++
	return c.FakeRepository.GetByTokenHash(ctx, h)
}
