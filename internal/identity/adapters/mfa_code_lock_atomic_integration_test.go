//go:build integration

// arch-test:no-timeout-needed — uses the per-test clone database; pgxpool internal conn
//   timeouts + the package-level test timeout bound execution.
//
// arch-test:no-synctest — real Postgres transactions; the handler reads the clock it is given.

package adapters_test

import (
	"crypto/rand"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	tsdb "github.com/leadkart/leadkart-go/internal/common/testsupport/db"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
)

// SQL-contract: a second-factor code lock commits with its security notice or not at all (ADR 0088), over
// the whole step-up and a real outbox that refuses the insert. A right code is never counted, so one that
// opens nothing leaves no lock either.
func TestCodeLock_CommitsWithItsNoticeOrNotAtAll(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	r := newMfaRig(t)
	logins, m := seedLogin(t, "code-lock-"+ids.NewV7().String()+"@example.test")
	who := m.PersonID()
	if err := r.repo.Add(t.Context(), r.confirmed(t, who.String())); err != nil {
		t.Fatal(err)
	}
	spendOnce(t, who.String())
	counts := newCodeCounts(t)
	for range mfa.CodesPerLock - 1 {
		if _, err := counts.Register(t.Context(), who.String(), mfa.StandardCodeLockPolicy(), mfaNow); err != nil {
			t.Fatal(err)
		}
	}
	nine := mfa.CodeCount{Failed: mfa.CodesPerLock - 1}

	now := mfaNow.Add(time.Minute)
	handler := command.NewLoginHandler(nil, logins, adapters.NewRefreshTokenFamilyRepository(pool, tx), nil,
		adapters.NewPersonRepository(pool, tx), nil, nil, func() time.Time { return now }, 0, 0, strongHash,
		func() refreshtoken.FamilyID { return "" }, func() refreshtoken.TokenID { return "" },
		adapters.NewPhantomLockoutRepository(pool, tx, []byte("code-lock-test-key-0123456789abcdef")), tx).
		WithMfa(command.MfaSettings{
			Factors: r.repo, Box: r.box, Events: adapters.NewOutboxEnqueuer(),
			Attempts: adapters.NewMfaAttemptBudgetPG(pool, tx, adapters.MfaAttemptLimit{PerMinute: 6, Burst: 10}),
			Codes:    counts, Strikes: adapters.NewMfaChallengeStrikesPG(pool, tx),
			NewFactorID: func() mfa.ID { return mfa.ID(ids.NewV7().String()) }, Rand: rand.Reader,
		})
	stepUp := func(code string) error {
		_, err := handler.NewStepUp().Handle(t.Context(), command.StepUpCommand{
			// No session has this family: a right code opens nothing.
			Session: command.SignedInSession{PersonID: who, LoginID: m.ID(), FamilyID: refreshtoken.FamilyID(ids.NewV7().String()), Platform: true}, Code: code,
		})
		return err
	}

	// A right tenth code that opens nothing: no lock, so nothing to tell.
	if err := stepUp(mfaCodeAt(t, now)); !errors.Is(err, command.ErrSessionNotCurrent) {
		t.Fatalf("right code on a session that is gone: %v", err)
	}
	if c, err := counts.Get(t.Context(), who.String()); err != nil || c != nine {
		t.Fatalf("after a right code that opened nothing: %+v (%v), want %+v", c, err, nine)
	}

	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN(t))
	if err != nil {
		t.Fatalf("connect as owner: %v", err)
	}
	t.Cleanup(func() { _ = owner.Close(t.Context()) })
	q := tsdb.New(owner)
	for _, stmt := range []func() error{
		func() error { return q.CreateFailOutboxFunction(t.Context()) },
		func() error { return q.CreateFailOutboxTrigger(t.Context()) },
	} {
		if err := stmt(); err != nil {
			t.Fatal(err)
		}
	}

	var wrong *command.MfaCodeInvalidError
	if err := stepUp(mfaCodeAt(t, now.Add(-time.Hour))); err == nil || errors.As(err, &wrong) {
		t.Fatalf("wrong tenth code with the outbox down: %v, want the registration's failure", err)
	}
	if c, err := counts.Get(t.Context(), who.String()); err != nil || c != nine {
		t.Fatalf("with the notice unwritable: %+v (%v), want nothing committed (%+v)", c, err, nine)
	}
}
