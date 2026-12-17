//go:build integration

// arch-test:no-timeout-needed — uses the per-package pgtest container; pgxpool conn timeouts and the
//   package test timeout bound execution.
//
// arch-test:no-synctest — real Postgres; the factor reads the clock it is given.
//
// arch-test:raw-sql-justified — the test seeds a person and reads the audit rows the command wrote.

package main

import (
	"bytes"
	"encoding/base64"
	"os"
	"strings"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
)

//nolint:gochecknoglobals // canonical TestMain shared-fixture pattern
var sharedPG *pgtest.Container

func TestMain(m *testing.M) {
	code := pgtest.RunMain(m, pgtest.Config{TruncateSchemas: []string{"identity"}}, func(c *pgtest.Container) { sharedPG = c })
	if err := goleak.Find(pgtest.GoleakOptions()...); err != nil && code == 0 {
		code = 1
	}
	os.Exit(code)
}

func ringEntry(id string, fill byte) string {
	key := make([]byte, 32)
	for i := range key {
		key[i] = fill*31 + byte(i)*7 + byte(i*i) // varied bytes: the keyring refuses a low-entropy key
	}
	return id + ":" + base64.StdEncoding.EncodeToString(key)
}

// Review sec1 I2: reseal moves every unrevoked factor to the front key, each with an audit row, and
// status counts per key id; the secret opens under the new keyring after the old key leaves it.
func TestMfaKeys_ResealMovesEveryFactorToTheFrontKeyAudited(t *testing.T) {
	ctx := t.Context()
	pool := sharedPG.Pool()
	old, err := keyring(ringEntry("k0", 1))
	if err != nil {
		t.Fatal(err)
	}
	repo := adapters.NewMfaRepositoryPG(pool, pg.NewTransactor(pool))
	secret := []byte("twenty byte secret!!")
	var factorIDs []string
	for range 2 {
		person := ids.NewV7().String()
		if _, err := pool.Exec(ctx, `INSERT INTO identity.persons (id, email, first_name, last_name, created_at)
			VALUES ($1, $2, 'Staff', 'Member', now())`, person, person+"@mfa-keys.test"); err != nil {
			t.Fatal(err)
		}
		f, err := mfa.NewFactor(ids.NewV7().String(), person, "jti-"+person, secret, old, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if err := repo.Add(ctx, f); err != nil {
			t.Fatal(err)
		}
		factorIDs = append(factorIDs, f.ID())
	}
	env := map[string]string{"LEADKART_POSTGRES__DSN": sharedPG.AppDSN(), "LEADKART_IDENTITY__MFA_KEYS": ringEntry("k1", 2) + "," + ringEntry("k0", 1)}
	getenv := func(k string) string { return env[k] }

	if err := run(ctx, []string{"reseal", "--reason", "short"}, &bytes.Buffer{}, getenv); err == nil {
		t.Fatal("a reseal with a short reason ran")
	}
	var out bytes.Buffer
	if err := run(ctx, []string{"reseal", "--reason", "rotate MFA key k0 out, ticket 5120"}, &out, getenv); err != nil {
		t.Fatalf("reseal: %v", err)
	}
	if !strings.Contains(out.String(), "resealed 2 factor(s) under k1") {
		t.Fatalf("reseal said %q", out.String())
	}
	out.Reset()
	if err := run(ctx, []string{"status"}, &out, getenv); err != nil {
		t.Fatalf("status: %v", err)
	}
	if !strings.Contains(out.String(), "k1 (front) factors=2 recovery_codes=0") || strings.Contains(out.String(), "k0 ") {
		t.Fatalf("status %q, want every factor under k1 and none under k0", out.String())
	}
	front, err := keyring(ringEntry("k1", 2))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range factorIDs {
		var got []byte
		if err := repo.UpdateByID(ctx, id, func(f *mfa.Factor) (bool, error) {
			got, err = f.OpenSecret(front)
			return false, err
		}); err != nil || !bytes.Equal(got, secret) {
			t.Fatalf("factor %s under k1 alone opens to %q, %v", id, got, err)
		}
	}
	var audited int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM common.audit_log_entry WHERE action = $1 AND payload->>'from_key_id' = 'k0'
		AND payload->>'to_key_id' = 'k1' AND payload->>'reason' = 'rotate MFA key k0 out, ticket 5120'`, audit.ActionMfaFactorResealed).Scan(&audited); err != nil {
		t.Fatal(err)
	}
	if audited != 2 {
		t.Fatalf("%d audit rows, want one per factor moved", audited)
	}
}
