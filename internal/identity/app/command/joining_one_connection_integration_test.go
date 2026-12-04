//go:build integration

// arch-test:no-timeout-needed — the test bounds its own run with context.WithTimeout; the
//   package-level `task ci:test:int -timeout=15m` bounds the rest.
//
// arch-test:parallel-safe — its own one-connection pool on the shared pgtest container, a fresh
//   person and a fresh company slug; no cross-test rows are read.
//
// arch-test:no-synctest — real Postgres transactions; the pool limit is the proof, which a
//   virtual clock cannot model.

// Re-review 3 N1: the join of an existing person re-reads, under the person row lock, whether the
// person became active in a company meanwhile. While a POST /users holds the tenant authority lock
// and the person row (a registration: the person row), a read that asked the pool for a second
// connection would wait for one that the requests queued on those locks hold: the API stalls for
// every tenant. The re-check reads on the join's own transaction.

package command_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/passwordpolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// A company registered for an existing person, active in no company, on a pool of ONE
// connection: the join holds that connection from its first write to its commit, so it completes
// only when every read inside it (the person row lock, the address re-read and the
// active-membership re-check) runs on the join's transaction.
func TestRegisterTenant_ReturningOwnerIsReadAgainOnTheJoinsOwnConnection(t *testing.T) {
	t.Parallel()
	cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN())
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	tx := pg.NewTransactor(pool)
	persons := adapters.NewPersonRepository(pool, tx)
	now := func() time.Time { return time.Date(2026, 5, 6, 12, 0, 0, 0, time.UTC) }

	suffix := ids.NewV7().String()[24:]
	addr, err := email.New("returning-" + suffix + "@one-connection.test")
	if err != nil {
		t.Fatalf("email: %v", err)
	}
	hash, err := person.NewPasswordHash("$argon2id$v=19$m=19456,t=2,p=1$c2FsdHkx$abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	returning, err := person.New(person.ID(ids.NewV7().String()), addr, "Returning", "Owner", hash, now())
	if err != nil {
		t.Fatalf("person: %v", err)
	}
	if err := persons.Add(t.Context(), returning); err != nil {
		t.Fatalf("seed the returning person: %v", err)
	}
	sl, err := slug.New("one-conn-" + suffix)
	if err != nil {
		t.Fatalf("slug: %v", err)
	}
	register := command.NewRegisterTenantHandler(
		tx, adapters.NewTenantRepository(pool, tx), persons, adapters.NewMembershipRepository(pool, tx),
		adapters.NewRoleRepository(pool, tx), adapters.NewRefreshTokenFamilyRepository(pool, tx), now,
		func() tenant.ID { return tenant.ID(ids.NewV7().String()) },
		func() person.ID { return person.ID(ids.NewV7().String()) },
		func() membership.ID { return membership.ID(ids.NewV7().String()) },
	).WithBreachChecker(passwordpolicy.Noop{})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	got, err := register.Handle(ctx, command.RegisterTenantCommand{
		Slug: sl, LegalName: "One Connection Pharma Pvt Ltd", DisplayName: "One Connection",
		AdminEmail: addr, AdminPassword: rigOldPassword, AdminFirstName: "Returning", AdminLastName: "Owner",
	})
	if err != nil {
		t.Fatalf("register for a returning owner on a one-connection pool: %v (a read inside the join waited for a second connection)", err)
	}
	if got.PersonID != returning.ID() {
		t.Fatalf("the company's owner is %s, want the returning person %s", got.PersonID, returning.ID())
	}
}
