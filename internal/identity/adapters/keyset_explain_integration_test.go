//go:build integration

// arch-test:no-timeout-needed — every test in this file uses the shared
//   pgtest container (per-package); pgxpool internal conn timeouts +
//   package-level `task ci:test:int -timeout=15m` already bound execution.
//   Per-test context.WithTimeout would be belt-and-suspenders against the
//   shared-pool + parallel-with-RLS canon shape.
//
// Serial on purpose (review RG1-M5): the plan gate bulk-loads memberships and runs ANALYZE as
// the owner. Rows are isolated by row-level security, the planner statistics are not: a gate
// planning at the same moment in another test would read them.

package adapters_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// TestKeysetMembershipsPage_UsesIndexUnderRLS verifies ADR 0038: the SHIPPED keyset statement
// ListActiveMembershipsInTenantPage plans as an Index Scan on idx_memberships_tenant_active_joined, under
// a custom and a generic plan, with real statistics (gathered as the owner, as autovacuum does) over a
// company of 3,200 members among 20 others of 200. The statement names its company itself
// (`tenant_id = $n`): the row-level-security qual is an OR with the platform flag, which the planner
// prices as a coin flip, so a statement that leaned on it alone was served by whichever index happened
// to be cheapest.
func TestKeysetMembershipsPage_UsesIndexUnderRLS(t *testing.T) {
	pool := repoFixture(t)
	ctx := t.Context()

	// Seed ----------------------------------------------------------------
	tx := pg.NewTransactor(pool)
	tenants := adapters.NewTenantRepository(pool, tx)
	persons := adapters.NewPersonRepository(pool, tx)
	memberships := adapters.NewMembershipRepository(pool, tx)

	addr, _ := email.New("admin@keyset-test.com")
	s, _ := slug.New("keyset-test-tenant")
	tn, _ := tenant.New(tenant.ID(ids.NewV7().String()), s, "Keyset Test Ltd", "Keyset", addr, testNow)
	if err := tenants.Add(ctx, tn); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	hash, _ := person.NewPasswordHash("$argon2id$v=19$m=65536,t=3,p=1$abcd$efgh")

	const seedCount = 200
	for i := 0; i < seedCount; i++ {
		paddr, _ := email.New(personEmailFor(i))
		p, _ := person.New(person.ID(ids.NewV7().String()), paddr, "User", string(rune('A'+i%26)), hash, testNow)
		if err := persons.Add(ctx, p); err != nil {
			t.Fatalf("seed person %d: %v", i, err)
		}
		m, _ := membership.New(membership.ID(ids.NewV7().String()), p.ID(), tn.ID(), membership.ID(""), testNow)
		ctxWithTenant := tenancy.WithID(ctx, tenancy.ID(tn.ID().String()))
		if err := memberships.Add(ctxWithTenant, m); err != nil {
			t.Fatalf("seed membership %d: %v", i, err)
		}
	}

	// Real statistics: the owner gathers them (the application role does not own the table, and PostgreSQL
	// then skips it with only a warning). Twenty other companies of 200 stand beside this one, so its
	// share of the table is the small slice a company's is; they go away with the test.
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO identity.tenant_memberships (id, person_id, tenant_id, status, joined_at)
		SELECT md5('km' || g)::uuid, md5('kp' || g)::uuid, md5('kt' || (g % 20))::uuid, 'active', now() - (g || ' minutes')::interval
		FROM generate_series(1, 4000) g`)
	require.NoError(t, err)
	// The company itself is a few thousand members (the seeded 200 plus these): a page is the first 51 of
	// an ordered walk, which only beats sorting the company's members once there are many to sort.
	_, err = owner.Exec(ctx, `INSERT INTO identity.tenant_memberships (id, person_id, tenant_id, status, joined_at)
		SELECT md5('ka' || g)::uuid, md5('kb' || g)::uuid, $1::uuid, 'active', now() - (g || ' minutes')::interval
		FROM generate_series(1, 3000) g`, tn.ID().String())
	require.NoError(t, err)
	t.Cleanup(func() {
		done := context.WithoutCancel(ctx)
		if err := pgtest.Purge(done, owner,
			`DELETE FROM identity.tenant_memberships WHERE tenant_id IN (SELECT md5('kt' || g)::uuid FROM generate_series(0, 19) g)`,
			`DELETE FROM identity.tenant_memberships WHERE id IN (SELECT md5('ka' || g)::uuid FROM generate_series(1, 3000) g)`); err != nil {
			t.Error(err)
		}
		if err := pgtest.Settle(done, owner, "identity.tenant_memberships"); err != nil {
			t.Error(err)
		}
	})
	_, err = owner.Exec(ctx, `ANALYZE identity.tenant_memberships`)
	require.NoError(t, err)

	// EXPLAIN under RLS scope --------------------------------------------
	st := pgtest.ShippedStatement(t, "sql/memberships.sql", "ListActiveMembershipsInTenantPage")
	args := st.Args(nil, map[string]any{
		"tenant_id": uuid.MustParse(tn.ID().String()), "before_joined_at": time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC),
		"before_id": uuid.Max, "limit": 51,
	})
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
		"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
	} {
		dbtx, err := pool.Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, dbtx, tn.ID().String())
		got, err := plan(dbtx)
		require.NoError(t, dbtx.Rollback(ctx))
		require.NoError(t, err)
		require.Contains(t, got, "Index Scan", "%s plan is not an index scan:\n%s", mode, got)
		require.Contains(t, got, "idx_memberships_tenant_active_joined", "%s plan does not walk the company's keyset index:\n%s", mode, got)
		require.False(t, strings.Contains(got, `"Node Type": "Seq Scan"`) && strings.Contains(got, `"Relation Name": "tenant_memberships"`),
			"%s plan falls back to a Seq Scan on tenant_memberships:\n%s", mode, got)
		require.NotContains(t, got, `"Node Type": "Sort"`, "%s plan sorts the company's members instead of walking the index in order:\n%s", mode, got)
	}
}

// personEmailFor builds a unique email per seeded person index.
func personEmailFor(i int) string {
	return "user" + string(rune('0'+i/100)) + string(rune('0'+(i/10)%10)) + string(rune('0'+i%10)) + "@keyset.test"
}

// _ keeps the context import live across future refactors.
var _ context.Context = context.Background() // arch-test:context-background — package-level type assertion, no *testing.T in scope
