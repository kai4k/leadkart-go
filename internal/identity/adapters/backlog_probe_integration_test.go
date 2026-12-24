//go:build integration

// arch-test:no-timeout-needed — the per-test clone database; pgxpool timeouts and
//   the package-level test timeout bound execution.
//
// SQL-CONTRACT COVERAGE (ADR 0062): the backlog gauges' hand-written reads run against the real
// outbox and phantom-lockout tables.

package adapters_test

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/obs"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/common/email"
)

func TestProbeBacklog_ReadsTheRealTables(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	seedTenant(t, adapters.NewTenantRepository(pool, pg.NewTransactor(pool))) // leaves an unpublished outbox row
	phantoms := adapters.NewPhantomLockoutRepository(pool, pg.NewTransactor(pool), []byte("backlog-probe-secret-0123456789a"))
	a, err := email.New("backlog-probe@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := phantoms.RegisterFailure(t.Context(), a, login.StandardLockoutPolicy(), time.Now()); err != nil {
		t.Fatal(err)
	}

	age, rows, err := obs.ProbeBacklog(t.Context(), pool)
	if err != nil {
		t.Fatal(err)
	}
	if age <= 0 || rows != 1 {
		t.Fatalf("oldest outbox age %s, phantom rows %d; want a positive age and 1 row", age, rows)
	}
}
