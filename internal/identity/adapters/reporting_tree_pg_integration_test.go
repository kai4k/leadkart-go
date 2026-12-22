//go:build integration

// arch-test:no-timeout-needed — every test in this file uses the shared pgtest container (per
// package); pgxpool internal conn timeouts and the package-level `task ci:test:int -timeout=15m`
// bound execution, and every statement carries t.Context().
//
// arch-test:no-synctest — the second trigger writer blocks on a real Postgres advisory lock across the wire protocol,
// which a virtual clock cannot advance.
//
// arch-test:raw-sql-reason — seeds members and persons in bulk (up to 5,000), sets a member's status and
// rewires reports_to with the trigger on or off, as the schema owner; the repositories create one member at a
// time and refuse by design the cycles and the over-deep chains this file must plant to prove the guards.
//
// SQL-CONTRACT COVERAGE for this file (ADR 0062, ADR 0076 H1-H12, ADR 0079): the reporting-tree reader
// (ReportingTreePG) against a real database: Subtree, Ancestors, EffectiveManager, IsCurrentMember and
// LeftMemberIDs over depth, an inactive member mid-chain, a leaver, another company, a cycle and the
// depth cap; the plan of the upward walk; and the trigger that stops the bad write in the first place.
// Every case in the ADR's hierarchy test matrix that is SQL lives here. The tests are serial (no
// t.Parallel): some disable the reports-to trigger for the whole table while they plant a cycle.

package adapters_test

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// treeCompany is one seeded company and its Company Owner's membership.
type treeCompany struct {
	TenantID     string
	MembershipID string
}

// treeWorld is a company on the shared pool plus a reader whose log and counter the tests can read.
type treeWorld struct {
	pool    *pgxpool.Pool
	seed    *guardWorld
	reader  *adapters.ReportingTreePG
	logs    *bytes.Buffer
	metrics *metric.ManualReader
	owner   treeCompany
}

func newTreeWorld(t *testing.T) treeWorld {
	t.Helper()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	logs := &bytes.Buffer{}
	reader := metric.NewManualReader()
	mp := metric.NewMeterProvider(metric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) }) // arch-test:context-background — cleanup runs after the test context is canceled
	w := treeWorld{
		pool: pool,
		seed: &guardWorld{seedTx: tx, persons: adapters.NewPersonRepository(pool, tx),
			members: adapters.NewMembershipRepository(pool, tx), roles: adapters.NewRoleRepository(pool, tx)},
		reader:  adapters.NewReportingTreePG(tx, slog.New(slog.NewTextHandler(logs, nil)), mp.Meter("test")),
		logs:    logs,
		metrics: reader,
	}
	w.owner = w.company(t)
	return w
}

// company seeds a company and its Company Owner (the effective manager of last resort, H5).
func (w treeWorld) company(t *testing.T) treeCompany {
	t.Helper()
	tn := seedTenant(t, adapters.NewTenantRepository(w.pool, w.seed.seedTx))
	_, owner := w.seed.member(t, tn.ID(), w.seed.ownerRole(t, tn.ID()))
	return treeCompany{TenantID: string(tn.ID()), MembershipID: string(owner.ID())}
}

// memberOf adds an active member to the company, reporting to nobody; the name is for the reader.
func (w treeWorld) memberOf(t *testing.T, c treeCompany, _ string) string {
	t.Helper()
	_, m := w.seed.member(t, tenant.ID(c.TenantID))
	return string(m.ID())
}

// step runs one named step of a world test.
func (treeWorld) step(t *testing.T, name string, fn func(*testing.T)) {
	t.Helper()
	// arch-test:serial — the steps share one world (one database, members changed in order), and a step
	// can rewire the tree the next one reads.
	t.Run(name, fn)
}

// ownerExec runs SQL as the schema owner (the application role cannot disable a trigger or seed
// raw rows, and nothing else should).
func (w treeWorld) ownerExec(t *testing.T, sql string, args ...any) error { // arch-test:bare-any-generic — variadic SQL arguments
	t.Helper()
	conn, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	if err != nil {
		t.Fatalf("owner connect: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }() // arch-test:context-background — close after the statement, whatever happened to the test context
	_, err = conn.Exec(t.Context(), sql, args...)
	return err
}

func (w treeWorld) mustOwnerExec(t *testing.T, sql string, args ...any) { // arch-test:bare-any-generic — variadic SQL arguments
	t.Helper()
	if err := w.ownerExec(t, sql, args...); err != nil {
		t.Fatalf("owner exec %q: %v", sql, err)
	}
}

func (w treeWorld) member(t *testing.T, name string) string {
	t.Helper()
	return w.memberOf(t, w.owner, name)
}

func (w treeWorld) reportsTo(t *testing.T, member, manager string) {
	t.Helper()
	w.mustOwnerExec(t, `UPDATE identity.tenant_memberships SET reports_to = $2 WHERE id = $1`, member, manager)
}

func (w treeWorld) leave(t *testing.T, member string) {
	t.Helper()
	w.mustOwnerExec(t, `UPDATE identity.tenant_memberships SET status = 'left', left_at = now() WHERE id = $1`, member)
}

func (w treeWorld) subtree(t *testing.T, tenantID, member string) []hierarchy.Node {
	t.Helper()
	nodes, err := w.reader.Subtree(t.Context(), tenancy.ID(tenantID), member)
	if err != nil {
		t.Fatalf("Subtree(%s): %v", member, err)
	}
	return nodes
}

func (w treeWorld) truncations(t *testing.T) int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := w.metrics.Collect(t.Context(), &rm); err != nil {
		t.Fatalf("collect metrics: %v", err)
	}
	var total int64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "leadkart.hierarchy.walk_truncated" {
				continue
			}
			if sum, ok := m.Data.(metricdata.Sum[int64]); ok {
				for _, dp := range sum.DataPoints {
					total += dp.Value
				}
			}
		}
	}
	return total
}

func byID(nodes []hierarchy.Node) map[string]hierarchy.Node {
	out := make(map[string]hierarchy.Node, len(nodes))
	for _, n := range nodes {
		out[n.ID] = n
	}
	return out
}

// H-1 to H-5, H-12: one world, many reads.
func TestReportingTreePG_SubtreeAndEffectiveManager(t *testing.T) {
	w := newTreeWorld(t)
	tid := w.owner.TenantID
	// owner -> a -> b -> c -> d ; r is a root with nobody under it
	a, b, c, d, r := w.member(t, "a"), w.member(t, "b"), w.member(t, "c"), w.member(t, "d"), w.member(t, "r")
	w.reportsTo(t, a, w.owner.MembershipID)
	w.reportsTo(t, b, a)
	w.reportsTo(t, c, b)
	w.reportsTo(t, d, c)
	w.leave(t, b) // an inactive member in the middle of the chain
	w.leave(t, d) // an inactive leaf

	w.step(t, "H-1 a report three levels down is in the subtree", func(t *testing.T) {
		got := byID(w.subtree(t, tid, a))
		for id, depth := range map[string]int{a: 0, b: 1, c: 2, d: 3} {
			if n, ok := got[id]; !ok || n.Depth != depth {
				t.Errorf("member %s: got %+v present=%v, want depth %d", id, n, ok, depth)
			}
		}
		if len(got) != 4 {
			t.Errorf("subtree has %d members, want 4", len(got))
		}
	})
	w.step(t, "H-2 an inactive member in the middle is included, and so is everyone under them", func(t *testing.T) {
		got := byID(w.subtree(t, tid, a))
		if n := got[b]; n.ID == "" || !n.Left {
			t.Errorf("b = %+v, want present and left", n)
		}
		if _, ok := got[c]; !ok {
			t.Error("c under the inactive b is missing")
		}
	})
	w.step(t, "H-3 an inactive leaf is included and flagged", func(t *testing.T) {
		got := byID(w.subtree(t, tid, c))
		if n := got[d]; n.ID == "" || !n.Left || n.Depth != 1 {
			t.Errorf("d = %+v, want present, left, depth 1", n)
		}
		if got[c].Left {
			t.Error("c must not have left")
		}
	})
	w.step(t, "H-4 a root with nobody under it is its own subtree", func(t *testing.T) {
		got := w.subtree(t, tid, r)
		if len(got) != 1 || got[0].ID != r || got[0].Left || got[0].Depth != 0 {
			t.Errorf("subtree(r) = %+v, want exactly r", got)
		}
	})
	w.step(t, "the member is first, and an unknown member has no subtree", func(t *testing.T) {
		if got := w.subtree(t, tid, a); got[0].ID != a {
			t.Errorf("first node = %s, want the member %s", got[0].ID, a)
		}
		if got := w.subtree(t, tid, uuid.NewString()); len(got) != 0 {
			t.Errorf("unknown member subtree = %+v, want none", got)
		}
	})
	w.step(t, "H-5 another company is unreachable", func(t *testing.T) {
		other := w.company(t)
		foreign := w.memberOf(t, other, "x")
		if err := w.ownerExec(t, `UPDATE identity.tenant_memberships SET reports_to = $2 WHERE id = $1`, a, foreign); err == nil {
			t.Fatal("a reports_to in another company was accepted; the composite foreign key must refuse it")
		}
		if got := w.subtree(t, tid, foreign); len(got) != 0 {
			t.Errorf("tenant A reading tenant B's member got %+v, want none", got)
		}
		if got := w.subtree(t, other.TenantID, a); len(got) != 0 {
			t.Errorf("tenant B reading tenant A's member got %+v, want none", got)
		}
	})
	w.step(t, "H-12 effective manager: the parent when active, else the nearest active above, else the owner", func(t *testing.T) {
		em := func(member string) string {
			got, err := w.reader.EffectiveManager(t.Context(), tenancy.ID(tid), member)
			if err != nil {
				t.Fatalf("EffectiveManager(%s): %v", member, err)
			}
			return got
		}
		if got := em(b); got != a {
			t.Errorf("b's effective manager = %s, want its active parent a", got)
		}
		if got := em(c); got != a {
			t.Errorf("c's effective manager = %s, want a (its parent b has left)", got)
		}
		if got := em(d); got != c {
			t.Errorf("d's effective manager = %s, want c", got)
		}
		w.leave(t, a)
		if got := em(c); got != w.owner.MembershipID {
			t.Errorf("c's effective manager with a and b gone = %s, want the owner %s", got, w.owner.MembershipID)
		}
		if got := em(r); got != w.owner.MembershipID {
			t.Errorf("a root's effective manager = %s, want the Company Owner %s", got, w.owner.MembershipID)
		}
	})
}

// The approvals decide rule (design 2026-11-29 §4.3) asks "is the decider an ancestor of the
// requester in the reports-to chain?" and answers it with the decider's Subtree; the notification
// of the nearest approver walks the requester's Ancestors. The two must be the same relation: for
// every pair (x, r) of a tree with a leaver in the middle, a second root and another branch,
// x is in Ancestors(r) exactly when r is in Subtree(x) and x is not r. Ancestors come nearest first
// with Depth the number of hops, the member never among them.
func TestReportingTreePG_AncestorsAreExactlyTheInverseOfSubtree(t *testing.T) {
	w := newTreeWorld(t)
	tid := w.owner.TenantID
	// owner -> a -> b -> c ; b -> d ; owner -> e ; r (a root of its own)
	a, b, c, d, e, r := w.member(t, "a"), w.member(t, "b"), w.member(t, "c"), w.member(t, "d"), w.member(t, "e"), w.member(t, "r")
	w.reportsTo(t, a, w.owner.MembershipID)
	w.reportsTo(t, b, a)
	w.reportsTo(t, c, b)
	w.reportsTo(t, d, b)
	w.reportsTo(t, e, w.owner.MembershipID)
	w.leave(t, b) // a leaver in the middle stays in both walks (H4)
	all := []string{w.owner.MembershipID, a, b, c, d, e, r}
	ancestors := func(member string) []hierarchy.Node {
		got, err := w.reader.Ancestors(t.Context(), tenancy.ID(tid), member)
		if err != nil {
			t.Fatalf("Ancestors(%s): %v", member, err)
		}
		return got
	}
	for _, x := range all {
		below := byID(w.subtree(t, tid, x))
		for _, req := range all {
			up := byID(ancestors(req))
			_, inSubtree := below[req]
			_, isAncestor := up[x]
			if want := inSubtree && x != req; isAncestor != want {
				t.Errorf("x=%s r=%s: x in Ancestors(r) = %v, r in Subtree(x)\\{x} = %v", x, req, isAncestor, want)
			}
		}
	}
	got := ancestors(c)
	if len(got) != 3 || got[0].ID != b || got[0].Depth != 1 || !got[0].Left || got[1].ID != a || got[1].Depth != 2 || got[2].ID != w.owner.MembershipID || got[2].Depth != 3 {
		t.Errorf("Ancestors(c) = %+v, want b (left, 1), a (2), the owner (3), nearest first", got)
	}
	if got := ancestors(r); len(got) != 0 {
		t.Errorf("a root's ancestors = %+v, want none", got)
	}
	if got := ancestors(uuid.NewString()); len(got) != 0 {
		t.Errorf("an unknown member's ancestors = %+v, want none", got)
	}
	other := w.company(t)
	if got, err := w.reader.Ancestors(t.Context(), tenancy.ID(other.TenantID), c); err != nil || len(got) != 0 {
		t.Errorf("another company reading c's ancestors = %+v (%v), want none", got, err)
	}
}

// The upward walk over a cycle written around the trigger never answers the member themself and
// reports the truncation (H9), as the downward walk does.
func TestReportingTreePG_AncestorsOverACycleExcludeTheMemberAndReport(t *testing.T) {
	w := newTreeWorld(t)
	tid := w.owner.TenantID
	x, y, z := w.member(t, "x"), w.member(t, "y"), w.member(t, "z")
	w.reportsTo(t, x, w.owner.MembershipID)
	w.reportsTo(t, y, x)
	w.reportsTo(t, z, y)
	w.mustOwnerExec(t, `ALTER TABLE identity.tenant_memberships DISABLE TRIGGER trg_memberships_reports_to_guard`)
	w.reportsTo(t, x, z) // x -> z -> y -> x
	w.mustOwnerExec(t, `ALTER TABLE identity.tenant_memberships ENABLE TRIGGER trg_memberships_reports_to_guard`)
	before := w.truncations(t)
	got, err := w.reader.Ancestors(t.Context(), tenancy.ID(tid), x)
	if err != nil {
		t.Fatalf("Ancestors over a cycle: %v", err)
	}
	if ids := hierarchy.IDs(got); !slices.Equal(ids, []string{z, y}) {
		t.Errorf("ancestors of x on the cycle = %v, want [z y] (never x)", ids)
	}
	if after := w.truncations(t); after <= before {
		t.Errorf("walk_truncated counter = %d, want it raised past %d", after, before)
	}
}

// The plan gate of the upward walk (no N+1, no table scan): over a 5,000-member company with
// statistics, both the custom and the generic plan read identity.tenant_memberships by unique-key
// probes on the member id only: every scan of the table is an Index Scan of a unique key whose
// condition fixes the id and every key column before it (pgtest.UniqueKeys, read from the catalogue,
// not pinned by name: the start row's tenant_id AND id may be served by either unique key, equally
// well, APR-M7), and the plan has no Seq Scan and no Hash Join (no read of the company's members as a set).
// Beside a long tail of 5,000 one-member companies (lane CR): there a generic plan that joined each
// manager on the company read it out of a Materialize of the company's members (idx_memberships_tenant).
func TestReportingTreePG_AncestorsPlanReadsThePrimaryKey(t *testing.T) {
	w := newTreeWorld(t)
	root := w.seedBigTree(t, 5000)
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(t.Context())) })
	tail := pgtest.Tail{Seed: "rt-tail", From: 1, To: 5000, Each: 1, Like: w.owner.TenantID}
	// the tail, and the 5,000-member tree seeded above: without the tree's own rows and persons the pages
	// of a 5,000-row seed stay behind and the next gate's plan is priced on them
	sharedPG.GiveBack(t, append([]pgtest.Rows{tail.Rows("identity.tenant_memberships")}, bigTreeRows(w.owner.TenantID)...)...)
	pgtest.SeedTail(t, owner, tail, "identity.tenant_memberships")
	nodes := w.subtree(t, w.owner.TenantID, root)
	deepest := nodes[len(nodes)-1] // ordered by depth: a leaf of the deepest level
	if got, err := w.reader.Ancestors(t.Context(), tenancy.ID(w.owner.TenantID), deepest.ID); err != nil || len(got) != deepest.Depth {
		t.Fatalf("Ancestors of a depth-%d leaf = %d nodes (%v), want %d", deepest.Depth, len(got), err, deepest.Depth)
	}
	// the unique keys of identity.tenant_memberships that contain id, read from the catalogue
	memberKeys := pgtest.UniqueKeysWith(t, w.pool, "identity.tenant_memberships", "id")

	st := pgtest.Statement{SQL: adapters.ReportingAncestorsSQL}
	args := []any{w.owner.TenantID, deepest.ID, int32(hierarchy.MaxReportingDepth)}
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(t.Context(), tx, args...) },
		"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(t.Context(), tx, args...) },
	} {
		var got string
		err := pg.NewTransactor(w.pool).WithinTxPgxTenant(t.Context(), w.owner.TenantID, func(_ context.Context, tx pgx.Tx) error {
			var perr error
			got, perr = plan(tx)
			return perr
		})
		require.NoError(t, err)
		require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s plan of the ancestors walk scans the table:\n%s", mode, got)
		require.NotContains(t, got, `"Node Type": "Hash Join"`, "%s plan of the ancestors walk hashes a set of members:\n%s", mode, got)
		memberKeys.RequireProbes(t, got, mode+" plan of the ancestors walk")
	}
}

// The plan gate of the effective manager (lane ST): over a 5,000-member company beside a long tail of
// 5,000 small companies, both the custom and the generic plan read identity.tenant_memberships only by
// unique-key probes on the member id (the walk up, each manager's status, the cap check), never the
// company's members as a set, and read no table by a sequential scan.
func TestReportingTreePG_EffectiveManagerPlanReadsThePrimaryKey(t *testing.T) {
	w := newTreeWorld(t)
	root := w.seedBigTree(t, 5000)
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(t.Context())) })
	tail := pgtest.Tail{Seed: "em-tail", From: 1, To: 5000, Each: 1, Like: w.owner.TenantID}
	tables := []string{"identity.tenant_memberships", "identity.roles", "identity.role_assignments"}
	var giveBack []pgtest.Rows
	for _, table := range tables {
		giveBack = append(giveBack, tail.Rows(table))
	}
	sharedPG.GiveBack(t, append(giveBack, bigTreeRows(w.owner.TenantID)...)...)
	pgtest.SeedTail(t, owner, tail, tables...)
	nodes := w.subtree(t, w.owner.TenantID, root)
	deepest := nodes[len(nodes)-1]
	if _, err := w.reader.EffectiveManager(t.Context(), tenancy.ID(w.owner.TenantID), deepest.ID); err != nil {
		t.Fatalf("EffectiveManager of a depth-%d leaf: %v", deepest.Depth, err)
	}
	memberKeys := pgtest.UniqueKeysWith(t, w.pool, "identity.tenant_memberships", "id")

	st := pgtest.Statement{SQL: adapters.ReportingEffectiveManagerSQL}
	args := []any{w.owner.TenantID, deepest.ID, int32(hierarchy.MaxReportingDepth)}
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(t.Context(), tx, args...) },
		"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(t.Context(), tx, args...) },
	} {
		var got string
		err := pg.NewTransactor(w.pool).WithinTxPgxTenant(t.Context(), w.owner.TenantID, func(_ context.Context, tx pgx.Tx) error {
			var perr error
			got, perr = plan(tx)
			return perr
		})
		require.NoError(t, err)
		require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s plan of the effective manager scans a table:\n%s", mode, got)
		require.NotContains(t, got, `"Node Type": "Hash Join"`, "%s plan of the effective manager hashes a set:\n%s", mode, got)
		memberKeys.RequireProbes(t, got, mode+" plan of the effective manager")
		// the fallback reads the Company Owner role's holders by the role, never the company's assignments
		pgtest.ParsePlan(t, got).Walk(func(n pgtest.PlanNode) {
			if n.Relation == "role_assignments" {
				require.Contains(t, n.IndexCond, "role_id = ", "%s plan of the effective manager reads role_assignments by %s:\n%s", mode, n.IndexName, got)
			}
		})
	}
}

// H-6, H-7, H-8: the guards. The trigger is the second line of defence; the read must still
// terminate when it is bypassed.
func TestReportingTreePG_GuardsAgainstCyclesAndDepth(t *testing.T) {
	w := newTreeWorld(t)
	tid := w.owner.TenantID
	x, y, z := w.member(t, "x"), w.member(t, "y"), w.member(t, "z")
	w.reportsTo(t, x, w.owner.MembershipID)
	w.reportsTo(t, y, x)
	w.reportsTo(t, z, y)

	w.step(t, "H-8 the trigger refuses a write that would close a cycle", func(t *testing.T) {
		for name, tc := range map[string]struct{ member, manager string }{
			"to self":          {x, x},
			"to a direct":      {x, y},
			"two levels below": {x, z},
		} {
			err := w.ownerExec(t, `UPDATE identity.tenant_memberships SET reports_to = $2 WHERE id = $1`, tc.member, tc.manager)
			if err == nil || !strings.Contains(err.Error(), "reporting") {
				t.Errorf("%s: err = %v, want the reporting-line trigger to refuse", name, err)
			}
		}
		if got := w.truncations(t); got != 0 {
			t.Errorf("refused writes raised the truncation counter: %d", got)
		}
	})

	w.step(t, "H-6 a cycle seeded with the trigger off terminates, distinct ids, and is reported", func(t *testing.T) {
		w.mustOwnerExec(t, `ALTER TABLE identity.tenant_memberships DISABLE TRIGGER trg_memberships_reports_to_guard`)
		w.reportsTo(t, x, z) // x -> z -> y -> x
		w.mustOwnerExec(t, `ALTER TABLE identity.tenant_memberships ENABLE TRIGGER trg_memberships_reports_to_guard`)
		nodes := w.subtree(t, tid, x)
		ids := hierarchy.IDs(nodes)
		slices.Sort(ids)
		if want := []string{x, y, z}; !slices.Equal(ids, sortedCopy(want)) {
			t.Errorf("cycle subtree ids = %v, want each of %v once", ids, want)
		}
		if got := w.truncations(t); got < 1 {
			t.Errorf("walk_truncated counter = %d, want it raised", got)
		}
		if !strings.Contains(w.logs.String(), "level=ERROR") || !strings.Contains(w.logs.String(), "walk truncated") {
			t.Errorf("no ERROR log for the cycle: %q", w.logs.String())
		}
		w.reportsTo(t, x, w.owner.MembershipID) // repair
	})

	w.step(t, "H-7 a chain deeper than the cap is cut at the cap, and reported", func(t *testing.T) {
		before := w.truncations(t)
		ids := w.seedChain(t, tid, hierarchy.MaxReportingDepth+6, z)
		nodes := w.subtree(t, tid, z)
		maxDepth := 0
		for _, n := range nodes {
			maxDepth = max(maxDepth, n.Depth)
		}
		if maxDepth != hierarchy.MaxReportingDepth {
			t.Errorf("deepest node = %d, want the walk cut at %d", maxDepth, hierarchy.MaxReportingDepth)
		}
		if len(nodes) != hierarchy.MaxReportingDepth+1 {
			t.Errorf("walk returned %d nodes, want %d (z plus %d levels)", len(nodes), hierarchy.MaxReportingDepth+1, hierarchy.MaxReportingDepth)
		}
		if got := w.truncations(t); got <= before {
			t.Errorf("walk_truncated counter = %d, want it raised past %d", got, before)
		}
		_ = ids
	})

	w.step(t, "H-8b the trigger refuses a chain over the cap", func(t *testing.T) {
		// a fresh chain of exactly the cap hangs off the owner; one more link must be refused
		w2 := newTreeWorld(t)
		ids := w2.seedChainTriggerOn(t, w2.owner.TenantID, hierarchy.MaxReportingDepth, w2.owner.MembershipID)
		extra := w2.seedMembers(t, w2.owner.TenantID, 1)[0]
		err := w2.ownerExec(t, `UPDATE identity.tenant_memberships SET reports_to = $2 WHERE id = $1`, extra, ids[len(ids)-1])
		if err == nil || !strings.Contains(err.Error(), "reporting") {
			t.Errorf("a chain over %d levels was accepted: %v", hierarchy.MaxReportingDepth, err)
		}
	})
}

// Review G4 scope M-15: the upward walk over a cycle written by raw SQL never answers the member
// themself, and reports the truncation like the downward walk does (H9).
func TestReportingTreePG_EffectiveManagerOverACycleExcludesTheMemberAndReports(t *testing.T) {
	w := newTreeWorld(t)
	tid := w.owner.TenantID
	x, y, z := w.member(t, "x"), w.member(t, "y"), w.member(t, "z")
	w.reportsTo(t, x, w.owner.MembershipID)
	w.reportsTo(t, y, x)
	w.reportsTo(t, z, y)
	w.mustOwnerExec(t, `ALTER TABLE identity.tenant_memberships DISABLE TRIGGER trg_memberships_reports_to_guard`)
	w.reportsTo(t, x, z) // x -> z -> y -> x
	w.mustOwnerExec(t, `ALTER TABLE identity.tenant_memberships ENABLE TRIGGER trg_memberships_reports_to_guard`)

	before := w.truncations(t)
	got, err := w.reader.EffectiveManager(t.Context(), tenancy.ID(tid), x)
	if err != nil {
		t.Fatalf("EffectiveManager over a cycle: %v", err)
	}
	if got == x {
		t.Errorf("a member's effective manager is the member themself (%s) on a cycle", got)
	}
	if got != z {
		t.Errorf("effective manager = %s, want the nearest active member above on the cycle (%s)", got, z)
	}
	if after := w.truncations(t); after <= before {
		t.Errorf("walk_truncated counter = %d, want it raised past %d", after, before)
	}
	if !strings.Contains(w.logs.String(), "walk truncated") {
		t.Errorf("no ERROR log for the cycle: %q", w.logs.String())
	}
	if !strings.Contains(w.logs.String(), "cycle_rows=1 capped_nodes=0") {
		t.Errorf("a cycle must be reported as a cycle, not as a depth cap: %q", w.logs.String())
	}
}

// Review G4 final M-5: the upward walk over a chain deeper than the cap reports a CAP, not a cycle.
func TestReportingTreePG_EffectiveManagerOverATooDeepChainReportsTheCap(t *testing.T) {
	w := newTreeWorld(t)
	tid := w.owner.TenantID
	ids := w.seedChain(t, tid, hierarchy.MaxReportingDepth+6, w.owner.MembershipID)
	before := w.truncations(t)
	if _, err := w.reader.EffectiveManager(t.Context(), tenancy.ID(tid), ids[len(ids)-1]); err != nil {
		t.Fatalf("EffectiveManager over a deep chain: %v", err)
	}
	if after := w.truncations(t); after <= before {
		t.Errorf("walk_truncated counter = %d, want it raised past %d", after, before)
	}
	if !strings.Contains(w.logs.String(), "cycle_rows=0 capped_nodes=1") {
		t.Errorf("a too-deep chain must be reported as the cap, not as a cycle: %q", w.logs.String())
	}
}

// Review G4 scope M-4: the trigger takes the tenant authority lock, so two writes that bypass the
// command (seed, import, repair SQL) cannot each pass the check against the committed tree and
// then close a cycle together: the second waits for the first, then sees it and refuses.
func TestReportingTreePG_TriggerSerialisesConcurrentWritesThatBypassTheCommand(t *testing.T) {
	w := newTreeWorld(t)
	a, b := w.member(t, "a"), w.member(t, "b")
	w.reportsTo(t, a, w.owner.MembershipID)
	w.reportsTo(t, b, w.owner.MembershipID)
	dsn := sharedPG.OwnerDSN()
	begin := func() pgx.Tx {
		conn, err := pgx.Connect(t.Context(), dsn)
		if err != nil {
			t.Fatalf("owner connect: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) }) // arch-test:context-background — close after the test context is canceled
		tx, err := conn.Begin(t.Context())
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		return tx
	}
	const set = `UPDATE identity.tenant_memberships SET reports_to = $2 WHERE id = $1`
	tx1, tx2 := begin(), begin()
	if _, err := tx1.Exec(t.Context(), set, a, b); err != nil { // a -> b, uncommitted
		t.Fatalf("first write: %v", err)
	}
	second := make(chan error, 1)
	secondDone := make(chan struct{})
	go func() {
		defer close(secondDone)
		_, err := tx2.Exec(t.Context(), set, b, a) // b -> a would close the cycle once tx1 commits
		second <- err
	}()
	// Deterministic, no timing window: either the second write completes while the first is open (the
	// trigger does not serialise: fail) or Postgres shows it queued on the first one's authority lock.
	if err := pgtest.RequireQueued(t.Context(), dsn, "UPDATE identity.tenant_memberships SET reports_to%",
		tx1.Conn().PgConn().PID(), secondDone); err != nil {
		t.Errorf("the second write must queue behind the first's authority lock (the trigger serialises writers): %v", err)
		require.NoError(t, tx1.Rollback(t.Context()))
		<-secondDone
		require.NoError(t, tx2.Rollback(t.Context()))
		return
	}
	if err := tx1.Commit(t.Context()); err != nil {
		t.Fatalf("commit first: %v", err)
	}
	err := <-second
	if err == nil || !strings.Contains(err.Error(), "reporting line would form a cycle") {
		t.Errorf("second write after the first committed: %v, want the cycle refused", err)
	}
	require.NoError(t, tx2.Rollback(t.Context())) // the failed statement left the transaction aborted; rollback ends it
}

// The membership repository's two reads behind the manager commands (ADR 0076 H8, L8): the
// height of the subtree under a member, cycle-safe and capped, and a member's direct reports of
// any status.
func TestMembershipRepository_SubtreeHeightAndDirectReports(t *testing.T) {
	w := newTreeWorld(t)
	tid := tenancy.ID(w.owner.TenantID)
	repo := adapters.NewMembershipRepository(w.pool, pg.NewTransactor(w.pool))
	a, b, c, d := w.member(t, "a"), w.member(t, "b"), w.member(t, "c"), w.member(t, "d")
	w.reportsTo(t, b, a)
	w.reportsTo(t, c, b)
	w.reportsTo(t, d, a)
	w.leave(t, b) // a leaver is still part of the tree

	height := func(id string) int {
		t.Helper()
		h, err := repo.GetSubtreeHeight(t.Context(), tenant.ID(tid), membership.ID(id))
		if err != nil {
			t.Fatalf("SubtreeHeight(%s): %v", id, err)
		}
		return h
	}
	for name, tc := range map[string]struct {
		id   string
		want int
	}{"a leaf": {c, 0}, "one level": {b, 1}, "two levels through an inactive member": {a, 2}, "an unknown member": {uuid.NewString(), 0}} {
		if got := height(tc.id); got != tc.want {
			t.Errorf("%s: height = %d, want %d", name, got, tc.want)
		}
	}

	reports, err := repo.ListDirectReports(t.Context(), tenant.ID(tid), membership.ID(a))
	if err != nil {
		t.Fatalf("ListDirectReports: %v", err)
	}
	got := make([]string, 0, len(reports))
	for _, m := range reports {
		got = append(got, m.ID().String())
	}
	if want := sortedCopy([]string{b, d}); !slices.Equal(sortedCopy(got), want) {
		t.Errorf("direct reports of a = %v, want %v (the inactive one included)", got, want)
	}

	// a cycle written around the trigger ends the walk instead of looping
	w.mustOwnerExec(t, `ALTER TABLE identity.tenant_memberships DISABLE TRIGGER trg_memberships_reports_to_guard`)
	w.reportsTo(t, a, c)
	w.mustOwnerExec(t, `ALTER TABLE identity.tenant_memberships ENABLE TRIGGER trg_memberships_reports_to_guard`)
	if h := height(a); h < 2 || h > hierarchy.MaxReportingDepth {
		t.Errorf("height of a member inside a cycle = %d, want it to terminate within the cap", h)
	}
}

func sortedCopy(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return out
}

// seedMembers inserts n active members straight into the tables (no HTTP, no hashing) and returns their ids.
func (w treeWorld) seedMembers(t *testing.T, tenantID string, n int) []string {
	t.Helper()
	members := make([]string, n)
	persons := make([]string, n)
	for i := range n {
		members[i], persons[i] = uuid.NewString(), uuid.NewString()
	}
	w.mustOwnerExec(t, `
INSERT INTO identity.persons (id, email, first_name, last_name, created_at)
SELECT p, 'seed-' || p || '@e2e.test', 'Seed', 'Member', now() FROM unnest($1::uuid[]) AS p`, persons)
	w.mustOwnerExec(t, `
INSERT INTO identity.tenant_memberships (id, person_id, tenant_id, status, joined_at)
SELECT m, p, $3::uuid, 'active', now() FROM unnest($1::uuid[], $2::uuid[]) AS s(m, p)`, members, persons, tenantID)
	return members
}

// seedChain makes n members, each reporting to the previous, the first to top, with the trigger off
// (a chain this deep can only exist through raw SQL).
func (w treeWorld) seedChain(t *testing.T, tenantID string, n int, top string) []string {
	t.Helper()
	ids := w.seedMembers(t, tenantID, n)
	w.mustOwnerExec(t, `ALTER TABLE identity.tenant_memberships DISABLE TRIGGER trg_memberships_reports_to_guard`)
	defer w.mustOwnerExec(t, `ALTER TABLE identity.tenant_memberships ENABLE TRIGGER trg_memberships_reports_to_guard`)
	w.linkChain(t, ids, top)
	return ids
}

func (w treeWorld) seedChainTriggerOn(t *testing.T, tenantID string, n int, top string) []string {
	t.Helper()
	ids := w.seedMembers(t, tenantID, n)
	// link top-down so every write sees a chain no deeper than the one it extends
	prev := top
	for _, id := range ids {
		w.reportsTo(t, id, prev)
		prev = id
	}
	return ids
}

func (w treeWorld) linkChain(t *testing.T, ids []string, top string) {
	t.Helper()
	managers := make([]string, len(ids))
	managers[0] = top
	copy(managers[1:], ids[:len(ids)-1])
	w.mustOwnerExec(t, `
UPDATE identity.tenant_memberships m SET reports_to = s.mgr
FROM unnest($1::uuid[], $2::uuid[]) AS s(id, mgr) WHERE m.id = s.id`, ids, managers)
}

// H-11: the whole tree of a 5,000-member company. ADR 0076 F2 budget: 5 ms at the 95th percentile
// on production hardware; a CI container is slower, so the test asserts correctness and a loose
// ceiling, and the benchmark records the number.
func TestReportingTreePG_WholeTreeOfFiveThousandMembers(t *testing.T) {
	w := newTreeWorld(t)
	// before the seed: the entry half takes the tables' storage, so the tree is written into a compact table
	sharedPG.GiveBack(t, bigTreeRows(w.owner.TenantID)...)
	root := w.seedBigTree(t, 5000)
	// the first call plans and warms the caches; the budget is for the steady state
	var best time.Duration
	var nodes []hierarchy.Node
	for i := range 20 {
		start := time.Now()
		nodes = w.subtree(t, w.owner.TenantID, root)
		if took := time.Since(start); i == 0 || took < best {
			best = took
		}
	}
	if len(nodes) != 5000 {
		t.Fatalf("subtree has %d members, want 5000", len(nodes))
	}
	t.Logf("whole tree of 5000 members, best of 20 warm reads: %v (ADR 0076 F2 budget: 5 ms p95 on production hardware)", best)
	if best > 250*time.Millisecond {
		t.Errorf("whole tree of 5000 took %v at best; a container is slower than production, but this is far outside the budget", best)
	}
}

// bigTreeRows are the rows a seedBigTree gate leaves in the shared tables: the company's memberships and
// the persons of its members (give back persons first, then the memberships that reference them).
func bigTreeRows(tenantID string) []pgtest.Rows {
	return []pgtest.Rows{
		{Table: "identity.persons", Where: "id IN (SELECT person_id FROM identity.tenant_memberships WHERE tenant_id = $1::uuid)", Args: []any{tenantID}},
		{Table: "identity.tenant_memberships", Where: "tenant_id = $1::uuid", Args: []any{tenantID}},
	}
}

// seedBigTree builds n members as a tree with fan-out 8 under one root and returns the root.
func (w treeWorld) seedBigTree(t *testing.T, n int) string {
	t.Helper()
	ids := w.seedMembers(t, w.owner.TenantID, n)
	managers := make([]string, n)
	for i := 1; i < n; i++ {
		managers[i] = ids[(i-1)/8]
	}
	// the root (index 0) has no manager; the others get one in a single statement
	w.mustOwnerExec(t, `
UPDATE identity.tenant_memberships m SET reports_to = s.mgr
FROM unnest($1::uuid[], $2::uuid[]) AS s(id, mgr) WHERE m.id = s.id`, ids[1:], managers[1:])
	// a real database has had autovacuum analyse a table this size; without statistics the planner
	// would price the tenant index as a handful of rows and the budget would measure that guess
	w.mustOwnerExec(t, `ANALYZE identity.tenant_memberships`)
	return ids[0]
}

// setStatus puts a member in one of the three states, as the schema owner.
func (w treeWorld) setStatus(t *testing.T, member, status string) {
	t.Helper()
	w.mustOwnerExec(t, `UPDATE identity.tenant_memberships SET status = $2 WHERE id = $1`, member, status)
}

func TestReportingTreePG_IsCurrentMember(t *testing.T) {
	w := newTreeWorld(t)
	tid := tenancy.ID(w.owner.TenantID)
	active, inactive, left := w.member(t, "act"), w.member(t, "ina"), w.member(t, "lef")
	w.setStatus(t, inactive, "inactive")
	w.setStatus(t, left, "left")
	other := w.company(t)
	for name, tc := range map[string]struct {
		tenant tenancy.ID
		member string
		want   bool
	}{
		"active":                  {tid, active, true},
		"inactive stays current":  {tid, inactive, true},
		"left":                    {tid, left, false},
		"unknown id":              {tid, "0190a000-0000-7000-8000-0000000000dd", false},
		"a member of another one": {tenancy.ID(other.TenantID), active, false},
	} {
		got, err := w.reader.IsCurrentMember(t.Context(), tc.tenant, tc.member)
		if err != nil {
			t.Fatalf("%s: IsCurrentMember: %v", name, err)
		}
		if got != tc.want {
			t.Errorf("%s: IsCurrentMember = %v, want %v", name, got, tc.want)
		}
	}
}

func TestReportingTreePG_LeftMemberIDs(t *testing.T) {
	w := newTreeWorld(t)
	tid := tenancy.ID(w.owner.TenantID)
	_, inactive, left := w.member(t, "act"), w.member(t, "ina"), w.member(t, "lef")
	w.setStatus(t, inactive, "inactive")
	w.setStatus(t, left, "left")
	got, err := w.reader.LeftMemberIDs(t.Context(), tid)
	if err != nil {
		t.Fatalf("LeftMemberIDs: %v", err)
	}
	if !slices.Equal(got, []string{left}) {
		t.Errorf("LeftMemberIDs = %v, want only the member who left (%s)", got, left)
	}
}

func TestReportingTreePG_SubtreeMarksLeft(t *testing.T) {
	w := newTreeWorld(t)
	tid := w.owner.TenantID
	active, inactive, left := w.member(t, "act"), w.member(t, "ina"), w.member(t, "lef")
	for _, m := range []string{active, inactive, left} {
		w.reportsTo(t, m, w.owner.MembershipID)
	}
	w.setStatus(t, inactive, "inactive")
	w.setStatus(t, left, "left")
	got := byID(w.subtree(t, tid, w.owner.MembershipID))
	for id, wantLeft := range map[string]bool{w.owner.MembershipID: false, active: false, inactive: false, left: true} {
		n, ok := got[id]
		if !ok {
			t.Errorf("member %s missing from the subtree", id)
			continue
		}
		if n.Left != wantLeft {
			t.Errorf("member %s: Left = %v, want %v", id, n.Left, wantLeft)
		}
	}
	up, err := w.reader.Ancestors(t.Context(), tenancy.ID(tid), active)
	if err != nil || len(up) != 1 || up[0].Left {
		t.Errorf("Ancestors(active) = %+v, %v; want the owner, not left", up, err)
	}
}

// Pins the existing rule: an inactive manager is passed over for the next active one above.
func TestReportingTreePG_EffectiveManagerSkipsInactive(t *testing.T) {
	w := newTreeWorld(t)
	tid := tenancy.ID(w.owner.TenantID)
	a, b, c := w.member(t, "a"), w.member(t, "b"), w.member(t, "c")
	w.reportsTo(t, a, w.owner.MembershipID)
	w.reportsTo(t, b, a)
	w.reportsTo(t, c, b)
	w.setStatus(t, b, "inactive")
	got, err := w.reader.EffectiveManager(t.Context(), tid, c)
	if err != nil {
		t.Fatalf("EffectiveManager: %v", err)
	}
	if got != a {
		t.Errorf("effective manager of c = %s, want a (%s): the inactive parent is skipped", got, a)
	}
}
