//go:build integration

// arch-test:no-timeout-needed — the per-test clone database; pgxpool timeouts and
//   the package-level test timeout bound execution.
//
//
// SQL-CONTRACT COVERAGE (ADR 0062) of LoginRepository (ADR 0079 amendment, 2026-12-09: a login is
// (company, email), one identity.membership_logins row per membership): the Argon2id PHC string
// and the UUID stamp survive an UPDATE → SELECT round trip through the pgx driver; a temporary
// password's expiry persists, and ending it early persists too; a membership with no row has no
// login; a write naming another owner is refused.

package adapters_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// seedLoginOwner is a fresh membership (tenant, person) with no login yet, and the repository.
func seedLoginOwner(t *testing.T, addr string) (*adapters.LoginRepository, *membership.Membership) {
	t.Helper()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	tn := seedTenant(t, adapters.NewTenantRepository(pool, tx))
	p := seedPerson(t, adapters.NewPersonRepository(pool, tx), addr)
	m, err := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tn.ID(), "", testNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := adapters.NewMembershipRepository(pool, tx).Add(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	return adapters.NewLoginRepository(pool, tx), m
}

// TestLoginStorage shares one database between its cases, which run one at a time and seed what they read.
func TestLoginStorage(t *testing.T) {
	t.Parallel()
	repoFixture(t)                                                         // holds the database from the first case to the last
	t.Run("UpdateByID_PasswordHashAndStampRoundTrip", func(t *testing.T) { // arch-test:serial shares the parent's database
		logins, m := seedLoginOwner(t, "rot-"+ids.NewV7().String()+"@example.test")
		ctx := t.Context()
		if _, err := logins.GetByID(ctx, m.ID()); !errors.Is(err, login.ErrNotFound) {
			t.Fatalf("a membership with no login: %v, want login.ErrNotFound", err)
		}

		newHash, _ := person.NewPasswordHash(strings.Replace(strongHash, "abcdef", "fedcba", 1))
		if err := logins.UpdateByID(ctx, login.OwnerOf(m), func(l *login.Login) (bool, error) {
			return true, l.ChangePassword(newHash, person.NewSecurityStamp(ids.NewV7()), testNow)
		}); err != nil {
			t.Fatalf("UpdateByID: %v", err)
		}
		got, err := logins.GetByID(ctx, m.ID())
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		if got.PasswordHash().String() != newHash.String() {
			t.Fatal("PasswordHash did not persist (text round-trip broken)")
		}
		if got.SecurityStamp().String() == "" || got.Owner() != login.OwnerOf(m) {
			t.Fatalf("stamp %q owner %+v: the UUID column or the owner did not round-trip", got.SecurityStamp(), got.Owner())
		}

		stranger := login.Owner{MembershipID: m.ID(), PersonID: person.ID(ids.NewV7().String()), TenantID: m.TenantID()}
		if err := logins.UpdateByID(ctx, stranger, func(*login.Login) (bool, error) { return true, nil }); !errors.Is(err, login.ErrNotFound) {
			t.Fatalf("a write naming another person: %v, want login.ErrNotFound", err)
		}
	})
	// ADR 0078, review ACR-C2: an admin's temporary password carries its expiry through the row, and
	// ending it early persists too.
	t.Run("UpdateByID_TemporaryPasswordExpiryRoundTrip", func(t *testing.T) { // arch-test:serial shares the parent's database
		logins, m := seedLoginOwner(t, "temp-expiry-"+ids.NewV7().String()+"@example.test")
		ctx := t.Context()

		tempHash, _ := person.NewPasswordHash(strings.Replace(strongHash, "abcdef", "abcabc", 1))
		expires := testNow.Add(24 * time.Hour)
		if err := logins.UpdateByID(ctx, login.OwnerOf(m), func(l *login.Login) (bool, error) {
			return true, l.ResetPasswordByAdmin(tempHash, person.NewSecurityStamp(ids.NewV7()), person.ID(ids.NewV7().String()), expires, testNow)
		}); err != nil {
			t.Fatalf("reset: %v", err)
		}
		got, err := logins.GetByID(ctx, m.ID())
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		if !got.TemporaryPasswordExpiresAt().Equal(expires) || !got.MustChangePassword() {
			t.Fatalf("after the reset: expiry %v must-change %v, want %v and true", got.TemporaryPasswordExpiresAt(), got.MustChangePassword(), expires)
		}

		ended := testNow.Add(time.Hour)
		if err := logins.UpdateByID(ctx, login.OwnerOf(m), func(l *login.Login) (bool, error) {
			return l.ExpireTemporaryPassword(ended), nil
		}); err != nil {
			t.Fatalf("expire: %v", err)
		}
		got, err = logins.GetByID(ctx, m.ID())
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		if !got.TemporaryPasswordExpired(ended) {
			t.Fatalf("after ending it: expiry %v, want expired at %v", got.TemporaryPasswordExpiresAt(), ended)
		}
	})
	// Every password write stores when it was set, and the sign-in candidates read it: an acceptance
	// undoes the counts an attempt put on other logins only when that password was set before the
	// lockout window (ADR 0079 amendment fix round 3, N1).
	t.Run("EveryPasswordWriteStoresWhenItWasSet", func(t *testing.T) { // arch-test:serial shares the parent's database
		addr := "set-at-" + ids.NewV7().String() + "@example.test"
		logins, m := seedLoginOwner(t, addr)
		ctx := t.Context()
		hash, _ := person.NewPasswordHash(strongHash)

		if err := logins.UpdateByID(ctx, login.OwnerOf(m), func(l *login.Login) (bool, error) {
			return true, l.ChangePassword(hash, person.NewSecurityStamp(ids.NewV7()), testNow)
		}); err != nil {
			t.Fatalf("change: %v", err)
		}
		got, err := logins.GetByID(ctx, m.ID())
		if err != nil {
			t.Fatal(err)
		}
		if !got.PasswordSetAt().Equal(testNow) {
			t.Fatalf("after a change, password set at %v, want %v", got.PasswordSetAt(), testNow)
		}

		reset := testNow.Add(time.Hour)
		if err := logins.UpdateByID(ctx, login.OwnerOf(m), func(l *login.Login) (bool, error) {
			return true, l.ResetPasswordByAdmin(hash, person.NewSecurityStamp(ids.NewV7()), person.ID(ids.NewV7().String()), reset.Add(time.Hour), reset)
		}); err != nil {
			t.Fatalf("reset: %v", err)
		}
		if got, err = logins.GetByID(ctx, m.ID()); err != nil {
			t.Fatal(err)
		}
		if !got.PasswordSetAt().Equal(reset) {
			t.Fatalf("after an admin reset, password set at %v, want %v", got.PasswordSetAt(), reset)
		}

		pool := repoFixture(t)
		e, _ := email.New(addr)
		_, candidates, err := adapters.NewAuthRouterPG(pool, pg.NewTransactor(pool)).ResolveByEmail(ctx, e)
		if err != nil {
			t.Fatalf("ResolveByEmail: %v", err)
		}
		if len(candidates) != 1 || !candidates[0].PasswordSetAt.Equal(reset) {
			t.Fatalf("candidates %+v, want one whose password was set at %v", candidates, reset)
		}
	})
}
