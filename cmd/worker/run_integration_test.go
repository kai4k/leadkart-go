//go:build integration

package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/jobs"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	ownerseed "github.com/leadkart/leadkart-go/internal/common/pgtest/ownerseed/db"
)

func TestMain(m *testing.M) {
	code := pgtest.Shared().RunMain(m)
	if err := goleak.Find(pgtest.GoleakOptions()...); err != nil {
		fmt.Fprintf(os.Stderr, "goleak: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

// TestRun_BootsReportsHealthyAndShutsDownCleanly is the worker's smoke test: it boots run (config, pool,
// privileges check, Redis, every module's wiring, outbox forwarder, router, river, admin listener)
// against a migrated database, proves the admin /ready and the -healthcheck probe answer, and that
// cancelling the context stops it with no error. TestMain's goleak check proves nothing is left running.
//
// arch-test:serial — t.Setenv: run reads its whole configuration from the process environment.
func TestRun_BootsReportsHealthyAndShutsDownCleanly(t *testing.T) {
	// arch-test:no-synctest — real Postgres, Redis and sockets; a fake clock cannot drive them.
	s := httptest.NewServer(http.NotFoundHandler())
	// Loopback, not ":port": Windows asks for a firewall exception for each rebuilt test binary that listens wider.
	admin := strings.TrimPrefix(s.URL, "http://")
	s.Close() // the port httptest just released is free for the admin listener
	db := pgtest.Shared().Database(t)
	// River's tables are made by cmd/migrate as the owner role; the worker only checks they exist.
	ownerPool, err := pgxpool.New(t.Context(), db.OwnerDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer ownerPool.Close()
	if err := jobs.Migrate(t.Context(), ownerPool); err != nil {
		t.Fatal(err)
	}
	if err := jobs.GrantApplicationRole(t.Context(), ownerPool); err != nil {
		t.Fatal(err)
	}
	// An expired inbox row and a dead session's token: the retention purge runs at start.
	conn, err := ownerPool.Acquire(t.Context()) // one session, for session_replication_role
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	seed, family := ownerseed.New(conn), uuid.NewString()
	for _, run := range []func(context.Context) error{
		func(ctx context.Context) error { return seed.WorkerReplicationRole(ctx, "replica") },
		seed.WorkerSeedExpiredInboxRow,
		func(ctx context.Context) error { return seed.WorkerSeedDeadFamily(ctx, family) },
		func(ctx context.Context) error { return seed.WorkerSeedExpiredToken(ctx, family) },
		func(ctx context.Context) error { return seed.WorkerReplicationRole(ctx, "origin") },
	} {
		if err := run(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for k, v := range map[string]string{
		"LEADKART_POSTGRES__DSN":        db.AppDSN,
		"LEADKART_REDIS__ADDR":          miniredis.RunT(t).Addr(),
		"LEADKART_JWT__KEY_ID":          "k1",
		"LEADKART_JWT__SIGNING_KEY":     rand.Text() + rand.Text(),
		"LEADKART_LISTEN__WORKER_ADMIN": admin,
	} {
		t.Setenv(k, v)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, os.Stderr) }()

	tick, give := time.NewTicker(100*time.Millisecond), time.After(60*time.Second)
	defer tick.Stop()
	for ready := false; !ready; {
		select {
		case err := <-done:
			t.Fatalf("run returned before it was ready: %v", err)
		case <-give:
			t.Fatal("worker admin /ready never answered 200")
		case <-tick.C:
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+admin+"/ready", nil)
			if resp, err := http.DefaultClient.Do(req); err == nil {
				_ = resp.Body.Close()
				ready = resp.StatusCode == http.StatusOK
			}
		}
	}
	for purged := false; !purged; {
		left, err := ownerseed.New(ownerPool).WorkerExpiredRowsLeft(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if purged = left == 0; purged {
			break
		}
		select {
		case <-give:
			t.Fatalf("the retention purge left %d expired rows", left)
		case <-tick.C:
		}
	}
	if err := healthcheck(); err != nil {
		t.Errorf("healthcheck against the running worker: %v", err)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("shutdown: %v", err)
		}
	case <-time.After(45 * time.Second):
		t.Fatal("run did not stop after its context was cancelled")
	}
}
