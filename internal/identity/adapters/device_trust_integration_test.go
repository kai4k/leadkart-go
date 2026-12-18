//go:build integration

// arch-test:no-timeout-needed — uses the shared pgtest container (per-package); pgxpool internal conn
//   timeouts + the package-level test timeout bound execution.
//
// arch-test:no-synctest — real Postgres planner and statements; no time-dependent logic.
//
// arch-test:raw-sql-justified — the tests read and seed identity.login_device_trust and
//   identity.login_device_failures directly: which rows a purge, a success clear or a trust leaves is the
//   contract, and the adapter deliberately exposes no read of rows.
//
// SQL-CONTRACT COVERAGE (ADR 0062): the known browser's trust statements (ListLoginDeviceTrust,
// TrustLoginDevice, PurgeLoginDeviceTrust) round-trip the password epoch, renew a trust and skip a login
// with no row; a right password deletes the counter row; and both purges plan on their age index with no
// sort (EXPLAIN gate, M3p).

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

func trustRowCount(t *testing.T, m membership.ID) int {
	t.Helper()
	var n int
	require.NoError(t, sharedPG.Pool().QueryRow(t.Context(), `SELECT count(*) FROM identity.login_device_trust WHERE membership_id = $1::uuid`, m.String()).Scan(&n))
	return n
}

// A trust is read back at the password epoch it was written at, a login the browser is not trusted on is
// absent, a renewal moves the epoch, and a login with no row is skipped.
//
// arch-test:parallel-safe — shared pgtest container; fresh logins and digests; no TruncateAll.
func TestDeviceTrust_RoundTripsTheEpochAndRenews(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	devices := adapters.NewDeviceCountRepository(pool, pg.NewTransactor(pool))
	_, a := seedLogin(t, "trust-a-"+ids.NewV7().String()[24:]+"@example.test")
	_, b := seedLogin(t, "trust-b-"+ids.NewV7().String()[24:]+"@example.test")
	d, other := newDigest(t), newDigest(t)
	epoch := lockoutBase.Add(-time.Hour).UTC()
	require.NoError(t, devices.Trust(t.Context(), d, []login.TrustGrant{
		{Login: a.ID(), PasswordSetAt: epoch},
		{Login: membership.ID(ids.NewV7().String()), PasswordSetAt: epoch}, // no login row: skipped
	}, lockoutBase))
	got, err := devices.Trusted(t.Context(), d, []membership.ID{a.ID(), b.ID()}, lockoutBase)
	require.NoError(t, err)
	require.Len(t, got, 1, "a login the browser is not trusted on is absent")
	require.True(t, got[a.ID()].Equal(epoch), "epoch %v, want %v", got[a.ID()], epoch)
	none, err := devices.Trusted(t.Context(), other, []membership.ID{a.ID()}, lockoutBase)
	require.NoError(t, err)
	require.Empty(t, none, "another browser is trusted on nothing")

	later := epoch.Add(48 * time.Hour)
	require.NoError(t, devices.Trust(t.Context(), d, []login.TrustGrant{{Login: a.ID(), PasswordSetAt: later}}, lockoutBase.Add(time.Hour)))
	got, err = devices.Trusted(t.Context(), d, []membership.ID{a.ID()}, lockoutBase)
	require.NoError(t, err)
	require.True(t, got[a.ID()].Equal(later), "a renewal moves the epoch")
	require.Equal(t, 1, trustRowCount(t, a.ID()))
}

// A right password deletes the browser's counter row: a counter is not a record, and a deleted row leaves
// no zero row for the purge to sort.
//
// arch-test:parallel-safe — shared pgtest container; fresh login and digest; no TruncateAll.
func TestDeviceCounts_ARightPasswordDeletesTheRow(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	devices := adapters.NewDeviceCountRepository(pool, pg.NewTransactor(pool))
	_, m := seedLogin(t, "dev-delete-"+ids.NewV7().String()[24:]+"@example.test")
	dg := newDigest(t)
	deviceRegister(t, devices.On(dg), m.ID(), lockoutBase)
	got, err := devices.On(dg).UpdateByIDOnSuccessfulLogin(t.Context(), m.ID(), lockoutBase.Add(time.Second), time.Time{})
	require.NoError(t, err)
	require.True(t, got.Cleared)
	if _, ok := deviceRow(t, m.ID(), dg); ok {
		t.Fatal("the cleared counter's row is still there")
	}
}

// The trust purge keeps what was renewed within 180 days and deletes older rows in bounded batches.
//
// arch-test:serial — counts the purge's own deletions; runs alone so no other test's rows are in it.
func TestDeviceTrust_PurgeKeepsTheRenewedAndIsBounded(t *testing.T) {
	pool := repoFixture(t)
	devices := adapters.NewDeviceCountRepository(pool, pg.NewTransactor(pool))
	_, m := seedLogin(t, "trust-purge-"+ids.NewV7().String()[24:]+"@example.test")
	now := lockoutBase.Add(adapters.DeviceTrustTTL + 24*time.Hour)
	fresh, stale := newDigest(t), newDigest(t)
	epoch := lockoutBase.Add(-time.Hour)
	require.NoError(t, devices.Trust(t.Context(), stale, []login.TrustGrant{{Login: m.ID(), PasswordSetAt: epoch}}, lockoutBase))
	require.NoError(t, devices.Trust(t.Context(), fresh, []login.TrustGrant{{Login: m.ID(), PasswordSetAt: epoch}}, now.Add(-time.Hour)))
	n, err := devices.TrustPurger().PurgeExpired(t.Context(), now, 1000)
	require.NoError(t, err)
	require.GreaterOrEqual(t, n, int64(1))
	got, err := devices.Trusted(t.Context(), fresh, []membership.ID{m.ID()}, now)
	require.NoError(t, err)
	require.Len(t, got, 1, "a trust renewed within 180 days was purged")
	got, err = devices.Trusted(t.Context(), stale, []membership.ID{m.ID()}, now)
	require.NoError(t, err)
	require.Empty(t, got, "a trust last renewed 181 days ago survived")

	for range 3 {
		require.NoError(t, devices.Trust(t.Context(), newDigest(t), []login.TrustGrant{{Login: m.ID(), PasswordSetAt: epoch}}, lockoutBase))
	}
	n, err = devices.TrustPurger().PurgeExpired(t.Context(), now, 1)
	require.NoError(t, err)
	require.LessOrEqual(t, n, int64(1), "a batch of 1 deleted more than 1")
}

// The two purges read their rows by their age index, with no sort, however many dead rows there are (review
// M3p: the counter purge used to sort every dead row, NULLs first, on each batch).
//
// Serial on purpose: the gate bulk-loads rows and runs ANALYZE as the owner; the planner statistics are
// shared by every test (see keyset_explain_integration_test.go).
func TestDeviceCounts_ThePurgesUseTheirAgeIndexes(t *testing.T) {
	pool := repoFixture(t)
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	// The foreign keys point at logins this gate does not create: the owner session skips them (a
	// planner gate over 60,000 rows, not a test of the keys).
	for _, stmt := range []string{
		`SET session_replication_role = replica`,
		// Counter rows: 60,000 browsers, a sixth of them dead (their window ended long ago).
		`INSERT INTO identity.login_device_failures (membership_id, device_key, failed_count, last_failed_at)
		 SELECT md5('dpl' || (g % 500))::uuid, sha256(('dpk' || g)::bytea), 1,
		        CASE WHEN g % 6 = 0 THEN now() - interval '40 days' ELSE now() - interval '2 minutes' END
		 FROM generate_series(1, 60000) g`,
		// Trust rows: 60,000 browsers, a sixth of them last renewed over 180 days ago.
		`INSERT INTO identity.login_device_trust (membership_id, device_key, password_set_at, trusted_at)
		 SELECT md5('dpl' || (g % 500))::uuid, sha256(('dpt' || g)::bytea), now() - interval '300 days',
		        CASE WHEN g % 6 = 0 THEN now() - interval '200 days' ELSE now() - interval '2 days' END
		 FROM generate_series(1, 60000) g`,
	} {
		_, err = owner.Exec(ctx, stmt)
		require.NoError(t, err)
	}
	sharedPG.GiveBack(t,
		pgtest.Rows{Table: "identity.login_device_failures", Where: `device_key IN (SELECT sha256(('dpk' || g)::bytea) FROM generate_series(1, 60000) g)`},
		pgtest.Rows{Table: "identity.login_device_trust", Where: `device_key IN (SELECT sha256(('dpt' || g)::bytea) FROM generate_series(1, 60000) g)`})
	sharedPG.Analyze(t, "identity.login_device_failures")
	sharedPG.Analyze(t, "identity.login_device_trust")

	now := time.Now().UTC()
	cases := []struct {
		name, index string
		args        map[string]any
	}{
		{"PurgeLoginDeviceFailures", "idx_login_device_failures_last_failed", map[string]any{
			"window_cutoff": now.Add(-15 * time.Minute), "now": now, "batch_size": int32(500)}},
		{"PurgeLoginDeviceTrust", "idx_login_device_trust_trusted_at", map[string]any{
			"cutoff": now.Add(-adapters.DeviceTrustTTL), "batch_size": int32(500)}},
	}
	for _, tc := range cases {
		st := pgtest.ShippedStatement(t, "sql/login_devices.sql", tc.name)
		args := st.Args(t, nil, tc.args)
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
			"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
		} {
			dbtx, err := pool.Begin(ctx)
			require.NoError(t, err)
			rlstest.SetSessionPlatformLocal(t, ctx, dbtx)
			got, err := plan(dbtx)
			require.NoError(t, dbtx.Rollback(ctx))
			require.NoError(t, err)
			t.Logf("EXPLAIN %s (%s):\n%s", tc.name, mode, got)
			require.Contains(t, got, `"Index Name": "`+tc.index+`"`, "%s %s plan does not use %s:\n%s", tc.name, mode, tc.index, got)
			require.NotContains(t, got, `"Node Type": "Sort"`, "%s %s plan sorts:\n%s", tc.name, mode, got)
			require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s %s plan scans the table:\n%s", tc.name, mode, got)
		}
	}
}

// The read ignores a trust last renewed more than 180 days ago, whether or not the purge job has run (F7
// re-review N6): the token's own life is renewed by any login's sign-in, so a login whose trust was last
// renewed long ago must not count while the worker is down.
//
// arch-test:parallel-safe — shared pgtest container; fresh login and digests; no TruncateAll.
func TestDeviceTrust_TheReadIgnoresATrustOlderThanTheTokensLife(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	devices := adapters.NewDeviceCountRepository(pool, pg.NewTransactor(pool))
	_, m := seedLogin(t, "trust-age-"+ids.NewV7().String()[24:]+"@example.test")
	now := lockoutBase.Add(adapters.DeviceTrustTTL + 24*time.Hour)
	epoch := lockoutBase.Add(-time.Hour)
	young, old := newDigest(t), newDigest(t)
	require.NoError(t, devices.Trust(t.Context(), young, []login.TrustGrant{{Login: m.ID(), PasswordSetAt: epoch}}, now.Add(-adapters.DeviceTrustTTL+time.Minute)))
	require.NoError(t, devices.Trust(t.Context(), old, []login.TrustGrant{{Login: m.ID(), PasswordSetAt: epoch}}, now.Add(-adapters.DeviceTrustTTL-time.Minute)))
	got, err := devices.Trusted(t.Context(), young, []membership.ID{m.ID()}, now)
	require.NoError(t, err)
	require.Len(t, got, 1, "a trust renewed inside 180 days was ignored")
	got, err = devices.Trusted(t.Context(), old, []membership.ID{m.ID()}, now)
	require.NoError(t, err)
	require.Empty(t, got, "a trust last renewed over 180 days ago counted with no purge")
}
