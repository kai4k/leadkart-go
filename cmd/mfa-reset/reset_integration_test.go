//go:build integration

// arch-test:no-timeout-needed — uses the per-package pgtest container; pgxpool conn timeouts and the
//   package test timeout bound execution.
//
// arch-test:no-synctest — real Postgres; the command reads the real clock.

package main

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/audit/audittest"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/refreshmint"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa/mfatest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

//nolint:gochecknoglobals // canonical TestMain shared-fixture pattern
var sharedPG *pgtest.Container

func TestMain(m *testing.M) {
	code := pgtest.RunMain(m, pgtest.Config{}, func(c *pgtest.Container) { sharedPG = c })
	if err := goleak.Find(pgtest.GoleakOptions()...); err != nil && code == 0 {
		code = 1
	}
	os.Exit(code)
}

const (
	ownerEmail = "sole.owner@mfa-reset.test"
	ownerHash  = "$argon2id$v=19$m=19456,t=2,p=1$c2FsdHkx$abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
	why        = "lost phone and codes, sole super user"
)

// must answers v, or fails the test on err.
func must[T any](v T, err error) func(t *testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// seedOwner adds a person who holds a password, a confirmed factor, a standing lock on their codes and an
// open session, and answers the membership and the factor's id.
func seedOwner(t *testing.T) (*membership.Membership, string) {
	t.Helper()
	ctx, pool, now := t.Context(), sharedPG.Pool(t), time.Now().UTC()
	tx := pg.NewTransactor(pool)
	addr := must(email.New(ownerEmail))(t)
	tn := must(tenant.New(tenancy.ID(ids.NewV7().String()), must(slug.New("mfa-reset-co"))(t), "Reset Test Pvt Ltd", "Reset Test", addr, now))(t)
	ok(t, adapters.NewTenantRepository(pool, tx).Add(ctx, tn))
	p := must(person.New(person.ID(ids.NewV7().String()), addr, "Sole", "Owner", now))(t)
	ok(t, adapters.NewPersonRepository(pool, tx).Add(ctx, p))
	m := must(membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tn.ID(), "", now))(t)
	ok(t, adapters.NewMembershipRepository(pool, tx).Add(ctx, m))
	hash := must(person.NewPasswordHash(ownerHash))(t)
	ok(t, adapters.NewLoginRepository(pool, tx).UpdateByID(ctx, login.OwnerOf(m), func(l *login.Login) (bool, error) {
		return true, l.ChangePassword(hash, person.NewSecurityStamp(ids.NewV7()), now)
	}))

	box, secret := mfatest.NewFakeBox("k1"), []byte("twenty byte secret!!")
	f := must(mfa.NewFactor(mfa.ID(ids.NewV7().String()), p.ID().String(), "", secret, box, now))(t)
	code := must(totp.GenerateCodeCustom(mfa.EncodeSecret(secret), now, totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1}))(t)
	ok(t, f.Confirm(code, box, now))
	ok(t, adapters.NewMfaRepositoryPG(pool, tx).Add(ctx, f))
	if spent, _, err := adapters.NewMfaAttemptBudgetPG(pool, tx, adapters.MfaAttemptLimit{PerMinute: 6, Burst: 10}).Spend(ctx, p.ID().String(), now); err != nil || !spent {
		t.Fatalf("spend: %t, %v", spent, err)
	}
	for range mfa.CodesPerLock {
		must(adapters.NewMfaCodeCountsPG(pool, tx).Register(ctx, p.ID().String(), mfa.StandardCodeLockPolicy(), now))(t)
	}
	fam := must(refreshtoken.NewFamily(refreshtoken.FamilyID(ids.NewV7().String()), refreshtoken.TokenID(ids.NewV7().String()), p.ID(), tn.ID(), "unit", must(refreshmint.Mint())(t).Hash, time.Hour, now))(t)
	ok(t, adapters.NewRefreshTokenFamilyRepository(pool, tx).Add(ctx, fam))
	return m, string(f.ID())
}

// Round 5, F2: the way back for a sole super user who lost the phone and the codes. The command ends the
// factor, the codes' lock, the stamps and the sessions through the staff reset's own code, keeps the
// password, leaves an audit row with no actor, and prints no email, secret or reason.
func TestMfaReset_ResetsOnePersonAndLeavesThePasswordAlone(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), sharedPG.Pool(t)
	tx := pg.NewTransactor(pool)
	m, factorID := seedOwner(t)
	who := m.PersonID().String()
	logins := adapters.NewLoginRepository(pool, tx)
	before := must(logins.GetByID(ctx, m.ID()))(t)
	getenv := func(k string) string { return map[string]string{"LEADKART_POSTGRES__DSN": sharedPG.AppDSN(t)}[k] }

	for name, args := range map[string][]string{
		"no email":      {"--reason", why},
		"no reason":     {"--email", ownerEmail},
		"short reason":  {"--email", ownerEmail, "--reason", "lost it"},
		"a stray word":  {"--email", ownerEmail, "--reason", why, "now"},
		"unknown email": {"--email", "nobody@mfa-reset.test", "--reason", why},
	} {
		if err := run(ctx, args, &bytes.Buffer{}, getenv); err == nil {
			t.Fatalf("%s: it ran", name)
		}
	}
	if _, err := adapters.NewMfaRepositoryPG(pool, tx).GetLive(ctx, who); err != nil {
		t.Fatalf("a refused command touched the factor: %v", err)
	}

	var out bytes.Buffer
	if err := run(ctx, []string{"--email", " Sole.Owner@mfa-reset.test ", "--reason", why}, &out, getenv); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if !strings.Contains(out.String(), "Sole Owner ("+who+")") || !strings.Contains(out.String(), factorID) || !strings.Contains(out.String(), "password is unchanged") {
		t.Fatalf("it said %q, want the person by name and id, the factor and that the password stands", out.String())
	}
	for _, private := range []string{ownerEmail, why, sharedPG.AppDSN(t), before.SecurityStamp().String()} {
		if strings.Contains(strings.ToLower(out.String()), strings.ToLower(private)) {
			t.Fatalf("it printed %q", private)
		}
	}

	if _, err := adapters.NewMfaRepositoryPG(pool, tx).GetLive(ctx, who); !errors.Is(err, mfa.ErrFactorNotFound) {
		t.Fatalf("live factor: %v, want none", err)
	}
	if c := must(adapters.NewMfaCodeCountsPG(pool, tx).Get(ctx, who))(t); c != (mfa.CodeCount{}) {
		t.Fatalf("count %+v, want none", c)
	}
	after := must(logins.GetByID(ctx, m.ID()))(t)
	if after.PasswordHash() != before.PasswordHash() || after.MustChangePassword() != before.MustChangePassword() {
		t.Fatal("the password changed")
	}
	if after.SecurityStamp() == before.SecurityStamp() {
		t.Fatal("the stamp stands: open access tokens go on")
	}
	if open := must(adapters.NewRefreshTokenFamilyRepository(pool, tx).ListActiveForPerson(ctx, m.PersonID()))(t); len(open) != 0 {
		t.Fatalf("%d open sessions, want none", len(open))
	}

	rows := audittest.CountActorlessByExactPayload(t, pool, audit.ActionMfaServerReset,
		map[string]string{"person_id": who, "factor_id": factorID, "reason": why, "source": "cmd/mfa-reset"})
	if rows != 1 {
		t.Fatalf("%d audit rows with no actor, want one", rows)
	}

	if err := run(ctx, []string{"--email", ownerEmail, "--reason", why}, &bytes.Buffer{}, getenv); !errors.Is(err, command.ErrMfaNotEnrolled) {
		t.Fatalf("a second reset: %v, want nothing left to reset", err)
	}
}
