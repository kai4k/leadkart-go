//go:build integration

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
)

// SQL-contract: the reseal's row lock, write and audit insert share one transaction.
//
// The factor row and its audit row commit together: on a pool of ONE connection a second
// transaction for the factor could never be served while the first holds the connection.
func TestResealMfaFactors_MovesAFactorInOneTransaction(t *testing.T) {
	t.Parallel()
	// Everyone else seals under k1, so only this factor is outside the front key.
	retired := mfaRig{repo: newMfaRig(t).repo, box: mfaBox(t, mfaKey(t, "retired", 9))}
	f := retired.confirmed(t, mfaPerson(t))
	if err := retired.repo.Add(t.Context(), f); err != nil {
		t.Fatalf("Add: %v", err)
	}
	cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN(t))
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	box := mfaBox(t, mfaKey(t, "k1", 7), mfaKey(t, "retired", 9))
	moved, err := adapters.ResealMfaFactors(ctx, adapters.NewMfaRepositoryPG(pool, pg.NewTransactor(pool)), box, "rotation", time.Now)
	if err != nil || moved != 1 {
		t.Fatalf("ResealMfaFactors = %d, %v; want 1 factor moved in one transaction", moved, err)
	}
}
