//go:build integration

// arch-test:no-synctest — a real Postgres can't be virtualised by synctest.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
)

// SQL-contract: the resealed factor and its audit row are written by one transaction. A second
// transaction would need a second connection, so the pool's acquire count tells them apart.
func TestResealMfaFactors_TheAuditRowCommitsWithTheFactor(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	pool := repoFixture(t)
	r := mfaRig{repo: adapters.NewMfaRepositoryPG(pool, pg.NewTransactor(pool)), box: mfaBox(t, mfaKey(t, "k1", 7))}
	if err := r.repo.Add(ctx, r.confirmed(t, mfaPerson(t))); err != nil {
		t.Fatalf("Add: %v", err)
	}
	rotated := mfaBox(t, mfaKey(t, "k2", 9), mfaKey(t, "k1", 7))
	before := pool.Stat().AcquireCount()
	if n, err := adapters.ResealMfaFactors(ctx, r.repo, rotated, "rotate", func() time.Time { return mfaNow }); err != nil || n != 1 {
		t.Fatalf("reseal = %d, %v", n, err)
	}
	// One for the list of factors, one for the only factor.
	if got := pool.Stat().AcquireCount() - before; got != 2 {
		t.Fatalf("connections acquired = %d, want 2: the factor and its audit row ran in separate transactions", got)
	}
}
