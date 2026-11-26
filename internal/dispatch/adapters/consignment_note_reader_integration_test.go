//go:build integration

// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn; package-level
// `task ci:test:int -timeout=15m` bounds execution.
// arch-test:parallel-safe — every test mints a FRESH tenant_id and the table is RLS-scoped, so tests are
// isolated by tenant.
// arch-test:raw-sql-justified — seeds 60,000 notes in one statement as the schema owner and reads the
// plans of the SHIPPED statement text (read out of the sqlc file); the repository inserts one aggregate
// at a time.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/query"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// C-3 on a real database: newest first, keyset-paged without skipping or repeating a note, narrowed by
// status and by the orders of a scope, and never another company's.
func TestConsignmentNoteReader_ListPagesNarrowsAndStaysInTheCompany(t *testing.T) {
	t.Parallel()
	pool := dispatchPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewConsignmentNoteRepository(pool, tx)
	reader := adapters.NewConsignmentNoteReader(pool, tx)
	tid, other := tenant.ID(ids.NewV7().String()), tenant.ID(ids.NewV7().String())
	base := nowUTC()

	add := func(tid tenant.ID, at time.Time) *consignmentnote.ConsignmentNote {
		cn, err := consignmentnote.New(consignmentnote.NewInput{
			ID: consignmentnote.ID(ids.NewV7().String()), TenantID: tid, OrderID: consignmentnote.OrderID(ids.NewV7().String()),
			CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 1000, CreatedByMembershipID: membership.ID(ids.NewV7().String()), Now: at,
		})
		require.NoError(t, err)
		require.NoError(t, repo.Add(t.Context(), cn))
		return cn
	}
	n1, n2, n3 := add(tid, base), add(tid, base.Add(time.Minute)), add(tid, base.Add(2*time.Minute))
	add(other, base.Add(time.Hour))
	require.NoError(t, repo.UpdateByID(t.Context(), tid, n2.ID(), func(c *consignmentnote.ConsignmentNote) (bool, error) {
		return true, c.MarkDispatched("DOCKET-1", membership.ID(ids.NewV7().String()), base.Add(3*time.Minute))
	}))

	idsOf := func(rows []query.ConsignmentNoteView) []string {
		out := make([]string, 0, len(rows))
		for _, r := range rows {
			out = append(out, r.ID)
		}
		return out
	}
	all, err := reader.ListNotes(t.Context(), tid, query.NoteListFilter{}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Equal(t, []string{n3.ID().String(), n2.ID().String(), n1.ID().String()}, idsOf(all), "newest first, this company only")

	first, err := reader.ListNotes(t.Context(), tid, query.NoteListFilter{}, pagination.Cursor{}, 2)
	require.NoError(t, err)
	cur := pagination.Cursor{SortValue: first[1].CreatedAt, ID: first[1].ID}
	next, err := reader.ListNotes(t.Context(), tid, query.NoteListFilter{}, cur, 2)
	require.NoError(t, err)
	require.Equal(t, []string{n1.ID().String()}, idsOf(next), "the page after the cursor, no repeat, no skip")

	dispatched, err := reader.ListNotes(t.Context(), tid, query.NoteListFilter{Status: "dispatched"}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Equal(t, []string{n2.ID().String()}, idsOf(dispatched))

	scoped, err := reader.ListNotes(t.Context(), tid, query.NoteListFilter{RestrictToOrders: true, OrderIDs: []string{n1.OrderID().String(), n3.OrderID().String()}}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Equal(t, []string{n3.ID().String(), n1.ID().String()}, idsOf(scoped), "only the notes of the scope's orders")
}

// The list statement keeps the tenant's keyset indexes under a custom AND a generic plan (its optional
// filters are catch-all terms a generic plan cannot fold away): never a scan of every company's notes.
func TestConsignmentNotesList_KeepsAnIndexUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(ctx) })
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO dispatch.consignment_notes (id, tenant_id, order_id, status, carrier_name, box_count, weight_grams, created_at, created_by_membership_id)
		SELECT gen_random_uuid(), md5('nt' || (g % 6))::uuid, gen_random_uuid(),
		       (ARRAY['pending','dispatched','in_transit','delivered','failed'])[1 + g % 5], 'BlueDart', 1, 1000,
		       now() - (g || ' minutes')::interval, gen_random_uuid()
		FROM generate_series(1, 60000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE dispatch.consignment_notes`)
	require.NoError(t, err)
	var tenantID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('nt0')::uuid`).Scan(&tenantID))

	st := pgtest.ShippedStatement(t, "sql/consignment_notes.sql", "ListConsignmentNotesPage")
	for name, status := range map[string]string{"unfiltered": "", "by status": "in_transit"} {
		args := st.Args(nil, map[string]any{"tenant_id": tenantID, "status": status, "restrict_orders": false, "order_ids": []string{},
			"cursor_created_at": pagination.FirstPageSortValue(), "cursor_id": uuid.Max, "row_limit": 51})
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(ctx, tx, args...) },
			"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(ctx, tx, args...) },
		} {
			tx, err := sharedPG.Pool().Begin(ctx)
			require.NoError(t, err)
			rlstest.SetSessionTenant(t, ctx, tx, tenantID.String())
			got, err := plan(tx)
			require.NoError(t, tx.Rollback(ctx))
			require.NoError(t, err)
			require.NotContains(t, got, "Seq Scan", "%s %s plan scans the whole table:\n%s", name, mode, got)
			require.Contains(t, got, "idx_cn_tenant_", "%s %s plan uses none of the tenant's indexes:\n%s", name, mode, got)
		}
	}
}
