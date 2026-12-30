//go:build integration

// arch-test:no-timeout-needed — every test in this file uses the shared
//   pgtest container (per-package); pgxpool internal conn timeouts +
//   package-level `task ci:test:int -timeout=15m` already bound execution.
//   Per-test context.WithTimeout would be belt-and-suspenders against the
//   shared-pool + parallel-with-RLS canon shape.
//
//
// SQL-CONTRACT COVERAGE for this file (ADR 0062 — adapter integration
// tests are SQL-contract-only; business-rule + state-machine coverage
// lives in refreshtokentest.FakeRepository unit tests):
//
//   - Multi-table write in same tx: Add persists the family row AND its
//     first token row (refresh_token_families + refresh_tokens) inside
//     ONE pgx tx. Read-side hydration walks both tables.
//   - GetByTokenHash performs the SQL JOIN from token-hash → family
//     (the lookup spans refresh_tokens → refresh_token_families) — the
//     fake approximates this by walking every family's token bag, but
//     the SQL path proves the index + JOIN both fire.
//   - UpdateByID/Rotate persists an INSERT of a new token row + UPDATE
//     of the previous-generation row (consumed + replaced_by_id) in a
//     SINGLE tx — the canonical RFC 9700 §4.13 rotation contract.

package adapters_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
)

const tokenTTL = 14 * 24 * time.Hour

// hashOf SHA-256s the token and hex-encodes the result — matching the
// production auth adapter. Tests only need a round-trippable TokenHash.
func hashOf(t *testing.T, s string) refreshtoken.TokenHash {
	t.Helper()
	sum := sha256.Sum256([]byte(s))
	hash, err := refreshtoken.NewTokenHash(hex.EncodeToString(sum[:]))
	if err != nil {
		t.Fatalf("token hash: %v", err)
	}
	return hash
}

// seedFamily creates the Person + Tenant + Family precondition for every
// refresh-token integration test.
func seedFamily(t *testing.T, persons *adapters.PersonRepository, tenants *adapters.TenantRepository, families *adapters.RefreshTokenFamilyRepository, secret string, before ...func(*refreshtoken.Family)) *refreshtoken.Family {
	t.Helper()
	tn := seedTenant(t, tenants)
	// Full UUIDv7 in the local-part avoids collisions on rapid parallel starts.
	p := seedPerson(t, persons, "rt-"+ids.NewV7().String()+"@example.test")

	fid := refreshtoken.FamilyID(ids.NewV7().String())
	hash := hashOf(t, secret)
	f, err := refreshtoken.NewFamily(fid, refreshtoken.TokenID(ids.NewV7().String()), p.ID(), tn.ID(), "iPhone 15 / Safari", hash, tokenTTL, time.Now().UTC())
	if err != nil {
		t.Fatalf("NewFamily: %v", err)
	}
	for _, apply := range before {
		apply(f)
	}
	if err := families.Add(t.Context(), f); err != nil {
		t.Fatalf("Add: %v", err)
	}
	return f
}

// TestRefreshTokenRepository shares one database between its cases, which run one at a time and seed what they read.
func TestRefreshTokenRepository(t *testing.T) {
	t.Parallel()
	repoFixture(t) // holds the database from the first case to the last
	// SQL-contract: Add writes family and first token in the same pgx tx;
	// GetByID hydrates from both tables.
	t.Run("Add_PersistsFamilyAndFirstTokenInSameTx", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		tx := pg.NewTransactor(pool)
		families := adapters.NewRefreshTokenFamilyRepository(pool, tx)
		persons := adapters.NewPersonRepository(pool, tx)
		tenants := adapters.NewTenantRepository(pool, tx)

		signedIn := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Microsecond)
		f := seedFamily(t, persons, tenants, families, "secret-token-1", func(f *refreshtoken.Family) { f.ContinueSignIn(signedIn) })

		// Round-trip: GetByID hydrates the family and token rows.
		got, err := families.GetByID(t.Context(), f.ID())
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		if len(got.AllTokens()) != 1 {
			t.Fatalf("token rows hydrated from child table: got %d want 1", len(got.AllTokens()))
		}
		if !got.SignedInAt().Equal(signedIn) {
			t.Fatalf("signed-in time round-trip: got %v want %v", got.SignedInAt(), signedIn)
		}
	})
	// SQL-contract: GetByTokenHash JOINs refresh_tokens → refresh_token_families.
	// Two halves:
	//
	//  1. EXPLAIN proves an Index Scan on the token_hash unique index.
	//  2. Observable: lookup hydrates the correct family.
	t.Run("GetByTokenHash_JoinsTokenToFamily", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		tx := pg.NewTransactor(pool)
		families := adapters.NewRefreshTokenFamilyRepository(pool, tx)
		persons := adapters.NewPersonRepository(pool, tx)
		tenants := adapters.NewTenantRepository(pool, tx)

		secret := "hash-resolves-token"
		f := seedFamily(t, persons, tenants, families, secret)
		hash := hashOf(t, secret)

		// Part 1: EXPLAIN proves Index Scan. Non-RLS table; no SET LOCAL needed.
		dbtx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = dbtx.Rollback(context.WithoutCancel(t.Context())) }()
		st := pgtest.ShippedStatement(t, "sql/refresh_tokens.sql", "GetRefreshTokenByHash")
		plan, err := st.Plan(t.Context(), dbtx, st.Args(t, []any{hash.String()}, nil)...)
		if err != nil {
			t.Fatalf("EXPLAIN: %v", err)
		}
		if !strings.Contains(plan, "Index") {
			t.Fatalf("EXPLAIN plan does not show an Index node — token_hash lookup falling back to scan; got:\n%s", plan)
		}
		if strings.Contains(plan, "Seq Scan") {
			t.Fatalf("EXPLAIN plan shows Seq Scan on refresh_tokens — index regression; got:\n%s", plan)
		}

		// Part 2: observable — lookup returns the correct family.
		got, err := families.GetByTokenHash(t.Context(), hash)
		if err != nil {
			t.Fatalf("GetByTokenHash: %v", err)
		}
		if got.ID() != f.ID() {
			t.Fatalf("family id round-trip: got %q want %q", got.ID(), f.ID())
		}
	})
	// SQL-contract: Rotate inside UpdateByID INSERTs the new token and UPDATEs
	// the previous row (consumed + replaced_by_id) in ONE pgx tx.
	t.Run("UpdateByID_RotateWritesNewTokenAndUpdatesOldInSameTx", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		tx := pg.NewTransactor(pool)
		families := adapters.NewRefreshTokenFamilyRepository(pool, tx)
		persons := adapters.NewPersonRepository(pool, tx)
		tenants := adapters.NewTenantRepository(pool, tx)

		originalSecret := "rotate-original"
		f := seedFamily(t, persons, tenants, families, originalSecret)

		originalHash := hashOf(t, originalSecret)
		newSecret := "rotate-next-gen"
		newHash := hashOf(t, newSecret)

		err := families.UpdateByID(t.Context(), f.ID(), func(f2 *refreshtoken.Family) (bool, error) {
			if err := f2.Rotate(originalHash, newHash, refreshtoken.TokenID(ids.NewV7().String()), tokenTTL, time.Now().UTC()); err != nil {
				return false, err
			}
			return true, nil
		})
		if err != nil {
			t.Fatalf("Rotate: %v", err)
		}

		got, err := families.GetByID(t.Context(), f.ID())
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		tokens := got.AllTokens()
		if len(tokens) != 2 {
			t.Fatalf("token rows after rotate: got %d want 2 (INSERT new + retain old)", len(tokens))
		}
		if !tokens[0].IsConsumed() {
			t.Fatal("old token row not UPDATE'd to is_consumed=true (multi-statement tx broken)")
		}
	})
	// The client binding and the replay counter (migration 20261120000006) survive the
	// round trip through the SQL: written when the token is consumed, moved by a replay,
	// read back on the next load.
	t.Run("UpdateByID_PersistsTheClientBindingAndTheReplayCounter", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		tx := pg.NewTransactor(pool)
		families := adapters.NewRefreshTokenFamilyRepository(pool, tx)
		persons := adapters.NewPersonRepository(pool, tx)
		tenants := adapters.NewTenantRepository(pool, tx)

		f := seedFamily(t, persons, tenants, families, "bind-original")
		original, next := hashOf(t, "bind-original"), hashOf(t, "bind-next")
		binding := strings.Repeat("ab", 32)
		now := time.Now().UTC()
		rotate := func(client string, at time.Time) refreshtoken.RotationOutcome {
			var out refreshtoken.RotationOutcome
			if err := families.UpdateByID(t.Context(), f.ID(), func(f2 *refreshtoken.Family) (bool, error) {
				var err error
				out, err = f2.RotateWithGrace(refreshtoken.RotationParams{NextTokenID: refreshtoken.TokenID(ids.NewV7().String()),
					Presented: original, Candidate: next, TTL: tokenTTL, GraceWindow: time.Minute, Client: client, Now: at,
				})
				return err == nil, err
			}); err != nil {
				t.Fatalf("rotate: %v", err)
			}
			return out
		}
		if out := rotate(binding, now); out != refreshtoken.RotationIssued {
			t.Fatalf("first presentation: %v", out)
		}
		if out := rotate(binding, now.Add(time.Second)); out != refreshtoken.RotationGraceReplay {
			t.Fatalf("replay: %v", out)
		}

		got, err := families.GetByID(t.Context(), f.ID())
		if err != nil {
			t.Fatal(err)
		}
		tokens := got.AllTokens()
		if tokens[0].ConsumedClient() != binding || tokens[0].GraceReplays() != 1 {
			t.Fatalf("consumed token: binding %q replays %d, want %q and 1", tokens[0].ConsumedClient(), tokens[0].GraceReplays(), binding)
		}
		if tokens[1].ConsumedClient() != "" || tokens[1].GraceReplays() != 0 {
			t.Fatalf("head token: binding %q replays %d, want none", tokens[1].ConsumedClient(), tokens[1].GraceReplays())
		}
	})
	// SQL-contract (final fix round): ListActiveForTenant returns only the live families
	// of ONE tenant, oldest first, at most limit of them; a revoked family leaves the list
	// (the tenant-suspension cascade relies on "revoke a page, ask again, until empty").
	t.Run("ListActiveForTenant_ScopesPagesAndSkipsRevoked", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		tx := pg.NewTransactor(pool)
		families := adapters.NewRefreshTokenFamilyRepository(pool, tx)
		persons := adapters.NewPersonRepository(pool, tx)
		tenants := adapters.NewTenantRepository(pool, tx)

		mine := seedFamily(t, persons, tenants, families, "tenant-list-1")
		others := seedFamily(t, persons, tenants, families, "tenant-list-2") // another tenant (seedFamily makes one per call)
		if mine.TenantID() == others.TenantID() {
			t.Fatal("setup: the two families must belong to different tenants")
		}
		// A second live family and a revoked one in the first tenant.
		extra := func(secret string, revoke bool) *refreshtoken.Family {
			p := seedPerson(t, persons, "rt-"+ids.NewV7().String()+"@example.test")
			f, err := refreshtoken.NewFamily(refreshtoken.FamilyID(ids.NewV7().String()), refreshtoken.TokenID(ids.NewV7().String()), p.ID(), mine.TenantID(), "d", hashOf(t, secret), tokenTTL, time.Now().UTC().Add(time.Second))
			if err != nil {
				t.Fatal(err)
			}
			if err := families.Add(t.Context(), f); err != nil {
				t.Fatal(err)
			}
			if revoke {
				if err := families.UpdateByID(t.Context(), f.ID(), func(loaded *refreshtoken.Family) (bool, error) {
					return true, loaded.Revoke("test", time.Now().UTC())
				}); err != nil {
					t.Fatal(err)
				}
			}
			return f
		}
		second := extra("tenant-list-3", false)
		extra("tenant-list-4", true)

		got, err := families.ListActiveForTenant(t.Context(), mine.TenantID(), 10)
		if err != nil {
			t.Fatalf("ListActiveForTenant: %v", err)
		}
		if len(got) != 2 || got[0].ID() != mine.ID() || got[1].ID() != second.ID() {
			t.Fatalf("got %d families, want the two live ones of the tenant, oldest first", len(got))
		}
		page, err := families.ListActiveForTenant(t.Context(), mine.TenantID(), 1)
		if err != nil || len(page) != 1 || page[0].ID() != mine.ID() {
			t.Fatalf("limit 1: %d families (%v), want the oldest", len(page), err)
		}
		if _, err := families.ListActiveForTenant(t.Context(), mine.TenantID(), 0); err == nil {
			t.Fatal("limit 0 must be refused")
		}
	})
}

// Business-rule and state-machine scenarios (ReuseDetection, Revoke,
// ListActiveForPerson revoked-filter) live in
// refreshtokentest.FakeRepository unit tests.
