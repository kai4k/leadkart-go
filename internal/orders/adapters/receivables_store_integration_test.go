//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; seeding is a bounded loop of short txs.
// arch-test:sql-contract — the receivables list, the due-date extension and the reminder log on real Postgres under RLS.
// arch-test:raw-sql-justified — seeds 60,000 receivables in one statement as the schema owner (FK triggers off: the plan, not the
// invoice graph, is under test) for the list's plan gate.

package adapters_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

// An invoice's due date lands on its receivable; the list is keyset on (due_on, invoice_id) under
// RLS; an extension rewrites only the receivable and leaves a history row; a reminder is logged.
func TestReceivableStore_ListExtendRemind(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	store := adapters.NewReceivableStore(pool, tx)
	tid, other := tenant.ID(uuid.NewString()), tenant.ID(uuid.NewString())
	actor := membership.ID(uuid.NewString())
	invA := seedInvoiceGraph(t, tx, tid, actor)
	invB := seedInvoiceGraph(t, tx, tid, actor)
	seedInvoiceGraph(t, tx, other, actor)
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))

	page, err := store.ListOpen(ctx, tid, query.ReceivableFilter{}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, page, 2, "the other company's receivable is invisible")
	require.Equal(t, "2027-01-01", page[0].DueOn.Format(time.DateOnly), "the invoice's printed due date reached the projection")
	require.Positive(t, page[0].OutstandingPaise)

	first, err := store.ListOpen(ctx, tid, query.ReceivableFilter{}, pagination.Cursor{}, 1)
	require.NoError(t, err)
	require.Len(t, first, 1)
	rest, err := store.ListOpen(ctx, tid, query.ReceivableFilter{}, pagination.Cursor{SortValue: first[0].DueOn, ID: first[0].InvoiceID}, 10)
	require.NoError(t, err)
	require.Len(t, rest, 1)
	require.NotEqual(t, first[0].InvoiceID, rest[0].InvoiceID, "keyset paging moves past the cursor row")

	from := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	late, err := store.ListOpen(ctx, tid, query.ReceivableFilter{DueFrom: &from}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Empty(t, late, "a due-date range excludes both rows")

	// extension
	policy := adapters.NewPolicyReplicaRepository(pool, tx)
	newID := func() string { return uuid.NewString() }
	change := command.NewChangeDueDateHandler(tx, store, policy, nil, newID)
	to := time.Date(2027, 3, 15, 0, 0, 0, 0, time.UTC)
	require.NoError(t, change.Handle(ctx, command.ChangeDueDateCommand{TenantID: tid, InvoiceID: invA.String(), DueOn: to, Reason: "customer asked", By: actor}))
	got, err := store.Get(ctx, tid, invA.String())
	require.NoError(t, err)
	require.Equal(t, "2027-03-15", got.DueOn.Format(time.DateOnly))
	inv, err := adapters.NewInvoiceRepository(pool, tx).GetByID(ctx, tid, invA)
	require.NoError(t, err)
	require.Equal(t, "2027-01-01", inv.DueOn().Format(time.DateOnly), "the printed due date never changes")
	require.ErrorIs(t, change.Handle(ctx, command.ChangeDueDateCommand{TenantID: tid, InvoiceID: invA.String(), DueOn: to, Reason: "again", By: actor}), receivable.ErrInvalid, "unchanged date")
	otherCtx := tenancy.WithID(t.Context(), tenancy.ID(other.String()))
	require.ErrorIs(t, change.Handle(otherCtx, command.ChangeDueDateCommand{TenantID: other, InvoiceID: invA.String(), DueOn: from, Reason: "x", By: actor}), receivable.ErrNotFound, "another company's invoice is not found")

	// reminder
	remind := command.NewLogReminderHandler(tx, store, nil, newID)
	_, err = remind.Handle(ctx, command.LogReminderCommand{TenantID: tid, InvoiceID: invB.String(), Channel: receivable.ChannelWhatsApp, Note: "sent link", By: actor})
	require.NoError(t, err)
	got, err = store.Get(ctx, tid, invB.String())
	require.NoError(t, err)
	require.NotNil(t, got.LastRemindedAt)
	log, err := store.Reminders(ctx, tid, invB.String())
	require.NoError(t, err)
	require.Len(t, log, 1)
	require.Equal(t, "whatsapp", log[0].Channel)

	_, err = remind.Handle(ctx, command.LogReminderCommand{TenantID: tid, InvoiceID: uuid.NewString(), Channel: receivable.ChannelCall, By: actor})
	require.ErrorIs(t, err, receivable.ErrNotFound)
}

// TestReceivablesList_UsesTheOpenDueIndex pins the plan of the shipped list statement under RLS
// and a generic plan: the keyset page is served by the open-due partial index, no Sort, no Seq Scan.
func TestReceivablesList_UsesTheOpenDueIndex(t *testing.T) {
	pool := ordersPool(t)
	// Realistic statistics (60 companies, 1,000 receivables each, a third of them paid: one company is a
	// small part of the table, as in production), seeded as the schema owner with the foreign keys off (the
	// plan, not the invoice graph, is under test) and given back after. With five companies a company was a
	// fifth of the table, and once the statistics were gathered (as the owner, below) the generic plan's
	// one-row estimate priced a scan of the whole table under a walk of the company's open receivables.
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(t.Context())) })
	sharedPG.GiveBack(t, pgtest.Rows{Table: "orders.receivables", Where: "tenant_id IN (SELECT md5('rl' || g)::uuid FROM generate_series(0, 59) g)"})
	_, err = owner.Exec(t.Context(), `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(t.Context(), `INSERT INTO orders.receivables (tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at,
			billed_paise, received_paise, credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
		SELECT md5('rl' || (g % 60))::uuid, gen_random_uuid(), gen_random_uuid(), md5('cl' || (g % 4000))::uuid, 'INV/' || g, now(),
		       1000, CASE WHEN g % 3 = 0 THEN 1000 ELSE 0 END, 0, CASE WHEN g % 3 = 0 THEN 0 ELSE 1000 END, now(), gen_random_uuid(), current_date + ((g % 400) - 300)
		FROM generate_series(1, 60000) g`)
	require.NoError(t, err)
	// as the owner: the application role does not own the table, and PostgreSQL skips its ANALYZE with
	// only a warning, which leaves the plan to whatever statistics an earlier test left behind
	_, err = owner.Exec(t.Context(), `ANALYZE orders.receivables`)
	require.NoError(t, err)
	var tid uuid.UUID
	require.NoError(t, owner.QueryRow(t.Context(), `SELECT md5('rl1')::uuid`).Scan(&tid))
	// The generic plan (what pgx may reach after five executions) of the shipped statement, with the
	// tenant set for its transaction only; no planner switch is set: on realistic statistics the planner
	// must choose the ordered walk of the open-due index itself. The list as it opens has a statement of
	// its own: under a generic plan the filtered one's catch-all arms collapse its estimate to one row,
	// and reading and sorting the company's open receivables then cost less than the walk (1295 measured).
	// The filtered one only narrows the company's open receivables: it keeps the index, never a scan.
	plan := func(name string, named map[string]any) string {
		t.Helper()
		tx, err := pool.Begin(t.Context())
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
		rlstest.SetSessionTenant(t, t.Context(), tx, tid.String())
		st := pgtest.ShippedStatement(t, "sql/receivables_list.sql", name)
		got, err := st.GenericPlan(t.Context(), tx, st.Args(t, nil, named)...)
		require.NoError(t, err)
		return got
	}
	keyset := map[string]any{"tenant_id": tid.String(), "has_cursor": false, "cursor_due_on": "1970-01-01", "cursor_id": uuid.Nil.String(), "row_limit": 51}
	opening := plan("ListReceivablesPageUnfiltered", keyset)
	require.True(t, strings.Contains(opening, "idx_orders_receivables_tenant_open_due"), "the opening page's plan does not use the open-due index:\n%s", opening)
	require.False(t, strings.Contains(opening, `"Node Type": "Sort"`) || strings.Contains(opening, `"Node Type": "Seq Scan"`), "the opening page's plan sorts or seq-scans:\n%s", opening)
	keyset["restrict_leads"], keyset["lead_ids"], keyset["due_to"] = false, []string{}, "2026-12-31"
	filtered := plan("ListReceivablesPage", keyset)
	require.True(t, strings.Contains(filtered, "idx_orders_receivables_tenant_open_due"), "the filtered page's plan leaves the open-due index:\n%s", filtered)
	require.NotContains(t, filtered, `"Node Type": "Seq Scan"`, "the filtered page's plan scans the table")
}
