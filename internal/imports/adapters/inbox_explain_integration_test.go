//go:build integration

// SQL-CONTRACT COVERAGE for this file (ADR 0062, ADR 0081; Task 11 review I2): the Import inbox's reads
// by parent and by id are planned under RLS with realistic statistics, each on its own index.
//
// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn timeouts + package-level
//   `task ci:test:int -timeout=15m` bound execution.
//
// arch-test:raw-sql-justified — seeds 100,000 inbox rows as the schema owner (the plan, not the hold
//   path, is under test) and plans the SHIPPED statements.

package adapters_test

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// Five companies of 20,000 rows each (a first MARG import of a mid-size distributor holds about that):
// batches waiting for 2,000 products (ten each), seven in ten resolved since. A row's read lists its
// children in every status on idx_imports_inbox_rows_tenant_waiting; the retry's and the dismissal's
// open children use a parent index; a chunk's rows lock by primary key; the open twin by its index; the
// open inbox page (the list's default view) on idx_imports_inbox_rows_open_created, past the resolved rows.
// Under a custom and a generic plan, never a scan of the company's inbox.
func TestInbox_ReadsByParentAndIDUseTheirIndexes(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	// beside the long tail of small companies a SaaS table holds (lane CR): 5,000 companies of one row
	tail := pgtest.Tail{Seed: "ib", From: 5, To: 5004, Each: 1, Like: pgtest.Company("ib", 0)}
	sharedPG.GiveBack(t, pgtest.Rows{Table: "imports.inbox_rows", Where: `tenant_id IN (SELECT md5('ib' || g)::uuid FROM generate_series(0, 4) g)`},
		tail.Rows("imports.inbox_rows"))
	_, err = owner.Exec(ctx, `INSERT INTO imports.inbox_rows (id, tenant_id, import_id, last_import_id, kind, source_key, fingerprint, payload,
			reasons, waiting_for_kind, waiting_for_key, status, record_id, resolved_state, created_by_membership_id, created_at, updated_at)
		SELECT gen_random_uuid(), md5('ib' || (g % 5))::uuid, md5('imp' || (g % 5))::uuid, md5('imp' || (g % 5))::uuid, 'batches', 'B' || g,
		       sha256(g::text::bytea), jsonb_build_object('source_key', 'B' || g, 'product_key', 'P' || (g / 5 % 2000), 'batch_number', 'NB' || g, 'mrp', '120.50'),
		       '[{"code":"waiting_for","field":"product_key"}]'::jsonb, 'products', 'P' || (g / 5 % 2000),
		       CASE WHEN g % 10 < 7 THEN 'resolved' ELSE 'open' END,
		       CASE WHEN g % 10 < 7 THEN gen_random_uuid() END, CASE WHEN g % 10 < 7 THEN 'created' END,
		       gen_random_uuid(), now() - (g || ' seconds')::interval, now()
		FROM generate_series(1, 100000) g`)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, tail, "imports.inbox_rows") // and analysed
	var tid uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('ib1')::uuid`).Scan(&tid))
	var ids []string
	rows, err := owner.Query(ctx, `SELECT id::text FROM imports.inbox_rows WHERE tenant_id = $1 LIMIT 500`, tid)
	require.NoError(t, err)
	ids, err = pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	keys := make([]string, 500)
	for i := range keys {
		keys[i] = fmt.Sprintf("P%d", i)
	}

	for _, tc := range []struct {
		query string
		named map[string]any
		want  []string
	}{
		{"ListInboxRowsWaitingOn", map[string]any{"tenant_id": tid.String(), "waiting_for_kind": "products", "waiting_for_key": "P7", "kinds": []string{"batches"}, "row_limit": 100},
			[]string{"idx_imports_inbox_rows_tenant_waiting"}},
		{"CountInboxRowsWaitingOn", map[string]any{"tenant_id": tid.String(), "waiting_for_kind": "products", "waiting_for_key": "P7", "kinds": []string{"batches"}},
			[]string{"idx_imports_inbox_rows_tenant_waiting"}},
		{"ListOpenInboxRowsWaitingOn", map[string]any{"tenant_id": tid.String(), "waiting_for_kind": "products", "waiting_for_keys": keys},
			[]string{"idx_imports_inbox_rows_open_waiting"}},
		{"LockInboxRowsByIDs", map[string]any{"tenant_id": tid.String(), "ids": ids}, []string{"inbox_rows_pkey"}},
		{"ListOpenInboxRowsPage", map[string]any{"tenant_id": tid.String(), "kinds": []string{}, "cursor_created_at": time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), "cursor_id": uuid.Max.String(), "row_limit": 51},
			[]string{"idx_imports_inbox_rows_open_created"}},
		{"ListOpenInboxRowsPage", map[string]any{"tenant_id": tid.String(), "kinds": []string{"batches"}, "cursor_created_at": time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), "cursor_id": uuid.Max.String(), "row_limit": 51},
			[]string{"idx_imports_inbox_rows_open_created"}},
		{"GetOpenInboxTwin", map[string]any{"tenant_id": tid.String(), "kind": "batches", "source_key": "B6", "fingerprint": `\x00`},
			[]string{"uq_imports_inbox_rows_open_twin"}},
	} {
		st := pgtest.ShippedStatement(t, "sql/inbox.sql", tc.query)
		args := st.Args(t, nil, tc.named)
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
			"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
		} {
			dbtx, err := importsPool(t).Begin(ctx)
			require.NoError(t, err)
			rlstest.SetSessionTenant(t, ctx, dbtx, tid.String())
			got, err := plan(dbtx)
			require.NoError(t, dbtx.Rollback(ctx))
			require.NoError(t, err, tc.query)
			t.Logf("%s (%s plan):\n%s", tc.query, mode, got)
			for _, idx := range tc.want {
				require.Contains(t, pgtest.IndexNames(got), idx, "%s %s plan misses its index:\n%s", tc.query, mode, got)
			}
			require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s %s plan scans the table:\n%s", tc.query, mode, got)
			if tc.query == "LockInboxRowsByIDs" {
				pgtest.UniqueKeysWith(t, importsPool(t), "imports.inbox_rows", "id").RequireProbes(t, got, tc.query+" "+mode)
				requireLocksInIDOrder(t, got, mode)
			}
		}
	}
}

// ListOpenInboxTwins (the hold's refresh probe) probes the open-twin unique index once per held row:
// 500 held rows against a company of 20,000, under a custom and a generic plan, never a scan.
func TestInbox_ListOpenTwinsUsesTheTwinIndex(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	// beside the long tail of small companies a SaaS table holds (lane CR): 5,000 companies of one row
	tail := pgtest.Tail{Seed: "tw", From: 5, To: 5004, Each: 1, Like: pgtest.Company("tw", 0)}
	sharedPG.GiveBack(t, pgtest.Rows{Table: "imports.inbox_rows", Where: `tenant_id IN (SELECT md5('tw' || g)::uuid FROM generate_series(0, 4) g)`},
		tail.Rows("imports.inbox_rows"))
	_, err = owner.Exec(ctx, `INSERT INTO imports.inbox_rows (id, tenant_id, import_id, last_import_id, kind, source_key, fingerprint, payload,
			reasons, status, created_by_membership_id, created_at, updated_at)
		SELECT gen_random_uuid(), md5('tw' || (g % 5))::uuid, md5('imp' || (g % 5))::uuid, md5('imp' || (g % 5))::uuid, 'products', 'P' || g,
		       sha256(g::text::bytea), jsonb_build_object('source_key', 'P' || g),
		       '[{"code":"clashes_with","field":"sku"}]'::jsonb, 'open', gen_random_uuid(), now(), now()
		FROM generate_series(1, 100000) g`)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, tail, "imports.inbox_rows") // and analysed
	var tid uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('tw1')::uuid`).Scan(&tid))
	kinds, keys, prints := make([]string, 500), make([]string, 500), make([]string, 500)
	for i := range kinds {
		g := 1 + 5*i // company tw1 holds g % 5 = 1
		kinds[i], keys[i] = "products", fmt.Sprintf("P%d", g)
		var fp string
		require.NoError(t, owner.QueryRow(ctx, `SELECT encode(sha256($1::text::bytea), 'hex')`, strconv.Itoa(g)).Scan(&fp))
		prints[i] = `"\\x` + fp + `"` // a bytea[] literal's element
	}

	st := pgtest.ShippedStatement(t, "sql/inbox.sql", "ListOpenInboxTwins")
	args := st.Args(t, nil, map[string]any{"tenant_id": tid.String(), "kinds": kinds, "source_keys": keys, "fingerprints": "{" + strings.Join(prints, ",") + "}"})
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
		"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
	} {
		dbtx, err := importsPool(t).Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, dbtx, tid.String())
		got, err := plan(dbtx)
		require.NoError(t, dbtx.Rollback(ctx))
		require.NoError(t, err)
		t.Logf("ListOpenInboxTwins (%s plan):\n%s", mode, got)
		require.Contains(t, pgtest.IndexNames(got), "uq_imports_inbox_rows_open_twin", "%s plan misses the twin index:\n%s", mode, got)
		require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s plan scans the table:\n%s", mode, got)
	}
}

// requireLocksInIDOrder requires LockInboxRowsByIDs to lock each row where it probes it, in the order of the
// sorted ids: a Nested Loop whose outer side sorts the asked ids and holds no lock, and whose inner side holds
// the plan's one LockRows (a nested loop keeps its outer order, so the rows are locked in id order and two
// writers never deadlock on one another), with no Sort above it that would hide a different lock order.
func requireLocksInIDOrder(t *testing.T, plan, mode string) {
	t.Helper()
	count := func(n pgtest.PlanNode, nodeType string) int {
		c := 0
		n.Walk(func(m pgtest.PlanNode) {
			if m.NodeType == nodeType {
				c++
			}
		})
		return c
	}
	root := pgtest.ParsePlan(t, plan)
	require.Equal(t, "Nested Loop", root.NodeType, "LockInboxRowsByIDs %s plan does not probe one id at a time:\n%s", mode, plan)
	require.Len(t, root.Plans, 2)
	outer, inner := root.Plans[0], root.Plans[1]
	require.Positive(t, count(outer, "Sort"), "LockInboxRowsByIDs %s plan does not sort the ids it locks:\n%s", mode, plan)
	require.Zero(t, count(outer, "LockRows"), "LockInboxRowsByIDs %s plan locks before it orders the ids:\n%s", mode, plan)
	require.Equal(t, 1, count(inner, "LockRows"), "LockInboxRowsByIDs %s plan does not lock where it probes:\n%s", mode, plan)
	require.Equal(t, 1, count(root, "LockRows"), "LockInboxRowsByIDs %s plan locks twice:\n%s", mode, plan)
}
