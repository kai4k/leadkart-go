//go:build integration

// SQL-CONTRACT: documents.renditions — the two reads of the archive probe a key.
//
// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer, whose startup
// is bounded in TestMain.
// arch-test:raw-sql-justified — the plan gate seeds 3,000 renditions in one statement as the schema owner, plans the
// SHIPPED statement text, and gives every row back.

package adapters_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

func TestRenditions_KeyReadUsesItsIndex(t *testing.T) {
	const seed, table = "rnd", "documents.renditions"
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })

	tid := pgtest.Company(seed, 0)
	tail := pgtest.Tail{Seed: seed, From: 5, To: 5004, Each: 1, Like: tid}
	sharedPG.GiveBack(t, pgtest.Rows{Table: table, Where: `tenant_id IN (SELECT md5($1::text || g)::uuid FROM generate_series(0, 4) g)`, Args: []any{seed}},
		tail.Rows(table))
	_, err = owner.Exec(ctx, `INSERT INTO documents.renditions (tenant_id, id, kind, source_id, source_version, variant, params_key,
	        number, template_version, object_key, sha256, size_bytes, page_count, trigger, rendered_at)
	   SELECT md5($1::text || (g % 5))::uuid, md5($1::text || 'r' || g)::uuid, 'invoice', md5($1::text || 's' || (g / 2))::uuid, 1,
	          (ARRAY['print', 'share'])[1 + g % 2], '', 'INV/' || g, 1, 'k' || g, sha256('x'), 100, 1, 'requested', now()
	   FROM generate_series(0, 2999) g`, seed)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, tail, table)

	var source, id, variant string
	require.NoError(t, owner.QueryRow(ctx, `SELECT source_id::text, id::text, variant FROM documents.renditions WHERE tenant_id = $1 LIMIT 1`, tid).
		Scan(&source, &id, &variant))

	for _, tc := range []struct {
		name, column string
		named        map[string]any
	}{
		{"GetRenditionByKey", "source_id", map[string]any{
			"tenant_id": tid, "kind": "invoice", "source_id": source, "source_version": 1, "variant": variant, "params_key": "",
		}},
		{"GetRenditionByID", "id", map[string]any{"tenant_id": tid, "id": id}},
	} {
		st := pgtest.ShippedStatement(t, "sql/renditions.sql", tc.name)
		key := pgtest.UniqueKeysWith(t, sharedPG.Pool(), table, tc.column)
		for mode, plan := range st.PlanBoth(t, sharedPG.Pool(), tid, st.Args(t, nil, tc.named)...) {
			key.RequireProbes(t, plan, tc.name+" "+mode)
		}
	}
}
