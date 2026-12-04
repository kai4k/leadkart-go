//go:build integration

// SQL-CONTRACT COVERAGE for this file (ADR 0062): the per-tenant authority
// lock is a transaction-scoped Postgres advisory lock. It must block a second
// transaction of the SAME tenant, leave other tenants alone, release at
// commit, and refuse to run outside a UnitOfWork transaction.
//
// arch-test:serial — the tests hold real locks; they run one at a time.

package adapters_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// lockHangGuard bounds a lock attempt that must not block. It is not a speed requirement: a
// transaction queued on an advisory lock never returns while the holder stays open, so only an
// attempt that is really blocked reaches it, however slow the machine (a 300 ms deadline here
// read a slow runner as a blocked lock).
const lockHangGuard = 30 * time.Second

// SQL contract: advisory xact lock serialises same-tenant writers. Each verdict rests on a fact,
// never on how fast the machine is: Postgres reports the second same-tenant transaction waiting on
// the lock, the other tenant's transaction commits while the holder is open, and the queued one
// gets the lock once the holder commits.
func TestAuthorityLockPG_SerialisesSameTenantWriters(t *testing.T) {
	pool := repoFixture(t)
	uow := pg.NewTransactor(pool)
	lock := adapters.NewAuthorityLockPG()
	tA := tenant.ID(ids.NewV7().String())
	tB := tenant.ID(ids.NewV7().String())

	// attempt takes tenantID's lock in a NEW transaction and commits it.
	attempt := func(tenantID tenant.ID) error {
		ctx, cancel := context.WithTimeout(t.Context(), lockHangGuard)
		defer cancel()
		return uow.WithinTx(tenancy.WithID(ctx, tenancy.ID(tenantID.String())), pg.TxScopeTenant, func(ctx context.Context) error {
			return lock.LockTenantAuthority(ctx, tenantID)
		})
	}

	queued := make(chan error, 1)
	err := uow.WithinTx(tenancy.WithID(t.Context(), tenancy.ID(tA.String())), pg.TxScopeTenant, func(ctx context.Context) error {
		if err := lock.LockTenantAuthority(ctx, tA); err != nil {
			return err
		}
		go func() { queued <- attempt(tA) }()
		blocked := make(chan error, 1)
		go func() {
			blocked <- pgtest.WaitUntilBlocked(t.Context(), sharedPG.OwnerDSN(), "%identity.authority:%")
		}()
		select {
		case err := <-queued:
			if err == nil {
				return errors.New("a second transaction of tenant A took the lock while the first held it")
			}
			return fmt.Errorf("a second transaction of tenant A ended while the first held its lock: %w", err)
		case err := <-blocked:
			if err != nil {
				return fmt.Errorf("the second transaction of tenant A never queued behind the first's lock: %w", err)
			}
		}
		if err := attempt(tB); err != nil {
			return fmt.Errorf("tenant B's lock blocked by tenant A's holder: %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("holder transaction: %v", err)
	}
	if err := <-queued; err != nil {
		t.Errorf("the queued transaction of tenant A did not get the lock at the first's commit: %v", err)
	}
	if err := attempt(tA); err != nil {
		t.Errorf("tenant A's lock not released at commit: %v", err)
	}
}

func TestAuthorityLockPG_RefusesToRunOutsideATransaction(t *testing.T) {
	lock := adapters.NewAuthorityLockPG()
	if err := lock.LockTenantAuthority(t.Context(), tenant.ID(ids.NewV7().String())); err == nil {
		t.Fatal("LockTenantAuthority outside a UnitOfWork transaction returned nil: the lock would release immediately and protect nothing")
	}
}
