//go:build integration

// arch-test:no-timeout-needed — t.Context() against the package's own container, whose startup is bounded in RunMain.
// arch-test:raw-sql-reason — sets and reads session settings (SET, set_config, SHOW): the state under test.

package pgtest_test

import (
	"fmt"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// nolint:gochecknoglobals // canonical TestMain shared-fixture pattern
var sharedPG *pgtest.Container

func TestMain(m *testing.M) {
	code := pgtest.RunMain(m, pgtest.Config{}, func(c *pgtest.Container) { sharedPG = c })
	if err := goleak.Find(pgtest.GoleakOptions()...); err != nil {
		fmt.Fprintf(os.Stderr, "goleak: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

// A test that SETs at session level must not hand its setting to the next test the pool gives the
// connection to: a planner switch or a tenant left on a pooled connection made later plan gates
// pass or fail by test order.
func TestPool_HandsAReleasedConnectionBackWithDefaultSettings(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := sharedPG.Pool(t)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	pid := conn.Conn().PgConn().PID()
	for _, set := range []string{"SET enable_bitmapscan = off", "SET plan_cache_mode = force_generic_plan",
		"SELECT set_config('app.tenant_id', '" + uuid.NewString() + "', false)"} {
		if _, err := conn.Exec(ctx, set); err != nil {
			t.Fatalf("%s: %v", set, err)
		}
	}
	conn.Release()

	// hold every connection the pool hands out until the released one comes back
	var held []*pgxpool.Conn
	defer func() {
		for _, c := range held {
			c.Release()
		}
	}()
	for range pool.Config().MaxConns {
		c, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire: %v", err)
		}
		held = append(held, c)
		if c.Conn().PgConn().PID() != pid {
			continue
		}
		var bitmap, cache, tenant string
		if err := c.QueryRow(ctx, `SELECT current_setting('enable_bitmapscan'), current_setting('plan_cache_mode'),
			coalesce(current_setting('app.tenant_id', true), '')`).Scan(&bitmap, &cache, &tenant); err != nil {
			t.Fatalf("read the settings: %v", err)
		}
		if bitmap != "on" || cache != "auto" || tenant != "" {
			t.Fatalf("the released connection came back with enable_bitmapscan=%s plan_cache_mode=%s app.tenant_id=%q", bitmap, cache, tenant)
		}
		return
	}
	t.Fatal("the pool never handed the released connection back")
}

// A connection released inside a transaction must go back to the pool without it. The real path there is
// a test whose deferred tx.Rollback ran on a cancelled context — pgx does not roll back on cancellation,
// and a pool release does not either — so the connection came back inside the transaction, RESET ALL
// succeeded inside it, and the next test's Begin joined that transaction instead of starting one and
// planned on a snapshot that kept every row the run had deleted visible.
func TestPool_HandsAConnectionLeftInATransactionBackWithoutIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, err := sharedPG.Pool(t).Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "BEGIN"); err != nil {
		t.Fatalf("BEGIN: %v", err)
	}
	if st := conn.Conn().PgConn().TxStatus(); st != 'T' {
		t.Fatalf("the connection is in %q after BEGIN, not in a transaction", st)
	}
	if !pgtest.ResetSession(conn.Conn()) {
		t.Fatal("ResetSession refused a connection it could have reset")
	}
	if st := conn.Conn().PgConn().TxStatus(); st != 'I' {
		t.Fatalf("the released connection is still in a transaction (TxStatus %q)", st)
	}
}
