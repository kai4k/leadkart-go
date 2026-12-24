//go:build integration

// arch-test:no-timeout-needed — the per-test clone database; pgxpool timeouts and
//   the package-level test timeout bound execution.
//
// SQL-CONTRACT COVERAGE (ADR 0062): what the session step relies on — the SHARE-lock read of a
// login waits for a password write, a rotation and a revocation of one refresh family serialise on
// its row, and the session-target lookup reads current state inside the caller's transaction.

package adapters_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
)

func TestLoginRepository_GetByIDForShare_WaitsForAPasswordWriterAndReadsItsResult(t *testing.T) {
	t.Parallel()
	logins, m := seedLoginOwner(t, "share-"+ids.NewV7().String()+"@example.test")
	tx := pg.NewTransactor(repoFixture(t))
	newHash, err := person.NewPasswordHash(strongHash)
	if err != nil {
		t.Fatal(err)
	}
	// The login row must be committed first, or the reader has no row to wait on.
	if err := logins.UpdateByID(t.Context(), login.OwnerOf(m), func(*login.Login) (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}

	release := make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free) // a failed assertion must not leave the writer parked
	holder := make(chan uint32, 1)
	written := make(chan error, 1)
	go func() {
		written <- tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
			ptx, _ := pg.TxFromContext(ctx)
			return logins.UpdateByID(ctx, login.OwnerOf(m), func(l *login.Login) (bool, error) {
				holder <- ptx.Conn().PgConn().PID() // the row is locked from here
				<-release
				return true, l.ChangePassword(newHash, person.NewSecurityStamp(ids.NewV7()), testNow)
			})
		})
	}()

	var hash string
	read := make(chan error, 1)
	readDone := make(chan struct{})
	pid := <-holder
	go func() {
		defer close(readDone)
		read <- tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
			cur, err := logins.GetByIDForShare(ctx, m.ID())
			if err == nil {
				hash = cur.PasswordHash().String()
			}
			return err
		})
	}()

	if err := pgtest.RequireQueued(t.Context(), sharedPG.OwnerDSN(t), "%membership_logins%FOR SHARE%", pid, readDone); err != nil {
		t.Fatalf("the share-lock read must wait for the password writer: %v", err)
	}
	free()
	if err := <-written; err != nil {
		t.Fatalf("writer: %v", err)
	}
	if err := <-read; err != nil {
		t.Fatalf("GetByIDForShare: %v", err)
	}
	if hash != newHash.String() {
		t.Fatal("the share-lock read did not see the committed password")
	}
}

func TestRefreshTokenFamilyRepository_UpdateByID_RotationAndRevocationSerialise(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	families := adapters.NewRefreshTokenFamilyRepository(pool, tx)
	secret := "rot-" + ids.NewV7().String()
	fam := seedFamily(t, adapters.NewPersonRepository(pool, tx), adapters.NewTenantRepository(pool, tx), families, secret)
	presented, next := hashOf(t, secret), hashOf(t, "next-"+secret)

	release := make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	holder := make(chan uint32, 1)
	rotated := make(chan error, 1)
	go func() {
		rotated <- tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
			ptx, _ := pg.TxFromContext(ctx)
			return families.UpdateByID(ctx, fam.ID(), func(f *refreshtoken.Family) (bool, error) {
				holder <- ptx.Conn().PgConn().PID()
				<-release
				return true, f.Rotate(presented, next, refreshtoken.TokenID(ids.NewV7().String()), time.Hour, fam.CreatedAt().Add(time.Minute))
			})
		})
	}()

	pid := <-holder
	revocationRead := make(chan struct{})
	revoked := make(chan error, 1)
	go func() {
		revoked <- families.UpdateByID(t.Context(), fam.ID(), func(f *refreshtoken.Family) (bool, error) {
			close(revocationRead)
			return true, f.Revoke("password_changed", time.Now().UTC())
		})
	}()
	if err := pgtest.RequireQueued(t.Context(), sharedPG.OwnerDSN(t), "%GetRefreshTokenFamilyByIDForUpdate%", pid, revocationRead); err != nil {
		t.Fatalf("the revocation must queue behind the rotation's row lock: %v", err)
	}
	free()
	if err := <-rotated; err != nil {
		t.Fatalf("rotation: %v", err)
	}
	if err := <-revoked; err != nil {
		t.Fatalf("revocation: %v", err)
	}
	got, err := families.GetByTokenHash(t.Context(), next)
	if err != nil {
		t.Fatalf("GetByTokenHash: %v", err)
	}
	if !got.IsRevoked() || got.RevokeReason() != "password_changed" {
		t.Fatalf("revoked=%v reason=%q; the revocation must survive the rotation", got.IsRevoked(), got.RevokeReason())
	}
}

func TestAuthRouterPG_CheckSessionTarget_ReadsCurrentState(t *testing.T) {
	t.Parallel()
	_, m := seedLoginOwner(t, "target-"+ids.NewV7().String()+"@example.test")
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	router := adapters.NewAuthRouterPG(pool, tx)
	ctx := t.Context()

	got, err := router.CheckSessionTarget(ctx, m.ID())
	if err != nil {
		t.Fatalf("CheckSessionTarget: %v", err)
	}
	if got.PersonID != m.PersonID() || got.TenantID != m.TenantID() || !got.MembershipActive || got.TenantStatus.String() == "" {
		t.Fatalf("new membership: %+v", got)
	}

	// Joined to the session transaction: it sees that transaction's uncommitted change.
	rollback := errors.New("roll back")
	err = tx.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		ptx, _ := pg.TxFromContext(ctx)
		if err := db.New(ptx).UpdateMembershipStatus(ctx, db.UpdateMembershipStatusParams{
			ID: pgconv.PgUUID(uuid.MustParse(m.ID().String())), Status: "left", LeftAt: pgconv.PgRequiredTimestamp(testNow),
		}); err != nil {
			return err
		}
		in, err := router.CheckSessionTarget(ctx, m.ID())
		if err != nil {
			return err
		}
		if in.MembershipActive {
			t.Error("the uncommitted leave must be visible inside its transaction")
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("transaction: %v", err)
	}
	if after, err := router.CheckSessionTarget(ctx, m.ID()); err != nil || !after.MembershipActive {
		t.Fatalf("after rollback: %+v %v", after, err)
	}

	if _, err := router.CheckSessionTarget(ctx, memberid.ID(ids.NewV7().String())); !errors.Is(err, membership.ErrNotFound) {
		t.Fatalf("unknown membership: %v, want membership.ErrNotFound", err)
	}
}
