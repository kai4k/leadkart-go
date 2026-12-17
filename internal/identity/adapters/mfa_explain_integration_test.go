//go:build integration

// arch-test:no-timeout-needed — uses the shared pgtest container (per-package); pgxpool internal conn
//   timeouts + the package-level test timeout bound execution.
//
// arch-test:no-synctest — real Postgres planner; no time-dependent logic.
//
// Serial on purpose: the gate bulk-loads factors and runs ANALYZE as the owner; the planner statistics
// are shared by every test (see keyset_explain_integration_test.go).
//
// EXPLAIN gate (review sec1 I1): every MFA read plans on its key, never a walk of the revoked history.

package adapters_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// Years of factors: 3,000 staff, each with ten revoked factors behind them (thirty thousand rows), a
// live factor for a third and a pending enrolment for a fifth; three codes left over on every
// revoked factor (spent or replaced) and ten live codes on every live one. Nearly every live factor
// sits under the front key, a few under the one before it.
func TestMfaReads_UseTheirIndexes(t *testing.T) {
	pool := repoFixture(t)
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	for _, stmt := range []string{
		`INSERT INTO identity.persons (id, email, first_name, last_name, created_at)
		 SELECT md5('mfp' || g)::uuid, 'mfa' || g || '@example.test', 'First' || g, 'Last' || g, now()
		 FROM generate_series(1, 3000) g`,
		// revoked history
		`INSERT INTO identity.mfa_factors (id, person_id, kind, secret_ciphertext, key_id, created_at, confirmed_at,
		     revoked_at, revoke_reason)
		 SELECT md5('mfr' || p || '-' || n)::uuid, md5('mfp' || p)::uuid, 'totp', '\x00'::bytea, 'k0',
		        now() - ((n + 1) || ' days')::interval, now() - ((n + 1) || ' days')::interval,
		        now() - (n || ' days')::interval, 'replaced'
		 FROM generate_series(1, 3000) p, generate_series(1, 10) n`,
		// live: a third of the staff, nearly all under the front key k1
		`INSERT INTO identity.mfa_factors (id, person_id, kind, secret_ciphertext, key_id, created_at, confirmed_at)
		 SELECT md5('mfl' || p)::uuid, md5('mfp' || p)::uuid, 'totp', '\x00'::bytea,
		        CASE WHEN p % 300 = 0 THEN 'k0' ELSE 'k1' END, now(), now()
		 FROM generate_series(1, 3000) p WHERE p % 3 = 0`,
		// pending: a fifth of the staff
		`INSERT INTO identity.mfa_factors (id, person_id, kind, secret_ciphertext, key_id, enrolment_challenge_id, created_at)
		 SELECT md5('mfq' || p)::uuid, md5('mfp' || p)::uuid, 'totp', '\x00'::bytea, 'k1', 'jti-' || p, now()
		 FROM generate_series(1, 3000) p WHERE p % 5 = 0`,
		`INSERT INTO identity.mfa_recovery_codes (factor_id, code_hmac, key_id, created_at, used_at, revoked_at)
		 SELECT md5('mfr' || p || '-' || n)::uuid, sha256(('mfc' || p || '-' || n || '-' || c)::bytea), 'k0',
		        now() - ((n + 1) || ' days')::interval,
		        CASE WHEN c = 1 THEN now() - ((n + 1) || ' days')::interval END,
		        CASE WHEN c > 1 THEN now() - (n || ' days')::interval END
		 FROM generate_series(1, 3000) p, generate_series(1, 10) n, generate_series(1, 3) c`,
		`INSERT INTO identity.mfa_recovery_codes (factor_id, code_hmac, key_id, created_at)
		 SELECT md5('mfl' || p)::uuid, sha256(('mfl' || p || '-' || c)::bytea), 'k1', now()
		 FROM generate_series(1, 3000) p, generate_series(1, 10) c WHERE p % 3 = 0`,
	} {
		_, err = owner.Exec(ctx, stmt)
		require.NoError(t, err)
	}
	persons := `id IN (SELECT md5('mfp' || g)::uuid FROM generate_series(1, 3000) g)`
	factors := `person_id IN (SELECT md5('mfp' || g)::uuid FROM generate_series(1, 3000) g)`
	sharedPG.GiveBack(t,
		pgtest.Rows{Table: "identity.mfa_recovery_codes", Where: `factor_id IN (SELECT id FROM identity.mfa_factors WHERE ` + factors + `)`},
		pgtest.Rows{Table: "identity.mfa_factors", Where: factors},
		pgtest.Rows{Table: "identity.persons", Where: persons})
	sharedPG.Analyze(t, "identity.persons")
	sharedPG.Analyze(t, "identity.mfa_factors")
	sharedPG.Analyze(t, "identity.mfa_recovery_codes")

	person := uuid.MustParse("0190a000-0000-7000-8000-0000000000ac")
	cases := []struct {
		name, index string
		args        map[string]any
	}{
		{"GetMfaFactorForUpdate", "mfa_factors_pkey", map[string]any{"id": uuid.MustParse("0190a000-0000-7000-8000-0000000000ad")}},
		{"GetLiveMfaFactorByPerson", "uq_mfa_factors_live_person", map[string]any{"person_id": person}},
		{"GetPendingMfaFactorByPerson", "uq_mfa_factors_pending_person", map[string]any{"person_id": person}},
		{"ListLiveMfaRecoveryCodes", "idx_mfa_recovery_codes_live", map[string]any{"factor_id": uuid.MustParse("0190a000-0000-7000-8000-0000000000ae")}},
		{"ListMfaFactorIDsSealedOutside", "idx_mfa_factors_unrevoked_key", map[string]any{"front_key_id": "k1"}},
		{"CountUnrevokedMfaFactorsByKey", "idx_mfa_factors_unrevoked_key", nil},
		{"CountLiveMfaRecoveryCodesByKey", "idx_mfa_recovery_codes_live_key", nil},
	}
	for _, tc := range cases {
		st := pgtest.ShippedStatement(t, "sql/mfa.sql", tc.name)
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
			require.True(t, strings.Contains(got, `"Index Name": "`+tc.index+`"`), "%s %s plan does not use %s:\n%s", tc.name, mode, tc.index, got)
			require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s %s plan scans the table:\n%s", tc.name, mode, got)
			require.NotContains(t, got, `"Node Type": "Sort"`, "%s %s plan sorts:\n%s", tc.name, mode, got)
		}
	}
}
