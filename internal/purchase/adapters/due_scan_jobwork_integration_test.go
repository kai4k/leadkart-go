//go:build integration

// arch-test:no-timeout-needed — bounded by the go test -timeout of the integration run.
// arch-test:sql-contract — the job-work return scan: which challans it reads, through which index, and the ledger's CHECK.
// arch-test:raw-sql-justified — plan and CHECK gates: bulk, backdated and deliberately invalid rows no repository can write.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/jobs"
)

func ownerConn(t *testing.T) *pgx.Conn {
	t.Helper()
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(t.Context())) })
	return owner
}

func TestScan_ClosedChallanNeverAlerts(t *testing.T) {
	b := newOpeningBooks(t)
	owner := ownerConn(t)
	tid := uuid.MustParse(b.tid.String())
	now := time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC)
	add := func(seq int, sent, state string) uuid.UUID {
		id := uuid.New()
		_, err := owner.Exec(t.Context(), `INSERT INTO purchase.jobwork_challans (id, tenant_id, number_seq, job_worker_id, challan_date, state,
		        lines, total_value_paise, version, created_at, updated_at, created_by_membership_id)
		   VALUES ($1, $2, $3, $4, $5::date, $6, '[]'::jsonb, 100, 0, now(), now(), gen_random_uuid())`,
			id, tid, seq, b.supplier.String(), sent, state)
		require.NoError(t, err)
		return id
	}
	overdue := add(1, "2025-11-01", "open")
	soon := add(2, "2025-12-30", "open") // due 2026-12-30, 30 days from the business day
	add(3, "2025-12-31", "open")         // a day outside the window
	add(4, "2025-10-01", "closed")
	repo := adapters.NewDueScanRepository(purchasePool(t), b.tx)

	tenants, err := repo.ListTenants(t.Context())
	require.NoError(t, err)
	require.Contains(t, tenants, tid, "a company with only an open challan is scanned")

	back, err := repo.ListChallansDueBack(t.Context(), tid, time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	require.Len(t, back, 2)
	require.Equal(t, overdue, back[0].ChallanID)
	require.Equal(t, soon, back[1].ChallanID)
	require.Equal(t, "JW-0002", back[1].Number)
	require.Equal(t, time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC), back[1].ReturnDueOn)
	require.Equal(t, b.supplier.String(), back[1].JobWorkerID.String())
	require.NotEmpty(t, back[1].JobWorkerName)

	scanner := jobs.NewScanner(repo, func() time.Time { return now })
	n, err := scanner.Scan(t.Context(), tid)
	require.NoError(t, err)
	require.Equal(t, 2, n)
	n, err = scanner.Scan(t.Context(), tid)
	require.NoError(t, err)
	require.Zero(t, n)
}

// The scan reads one company's open challans by date from their own partial index, however many closed
// challans and however many other companies the table holds.
func TestDueScan_ChallansDueBackPlan(t *testing.T) {
	ctx := t.Context()
	const seed = "jwd"
	owner := ownerConn(t)
	tail := pgtest.Tail{Seed: seed, From: 1, To: 3000, Each: 4, Like: pgtest.Company(seed, 0)}
	// The job workers exist, as the FK requires. Without them the planner reads other tests' suppliers, sees almost no overlap
	// with the challans' job_worker_id and costs a merge join that stops early, which hides the by-date index.
	suppliers := tail
	suppliers.Each = 20
	sharedPG.GiveBack(t,
		pgtest.Rows{Table: "purchase.jobwork_challans", Where: `tenant_id = md5($1::text || '0')::uuid`, Args: []any{seed}},
		pgtest.Rows{Table: "purchase.suppliers", Where: `tenant_id = md5($1::text || '0')::uuid`, Args: []any{seed}},
		tail.Rows("purchase.jobwork_challans"), suppliers.Rows("purchase.suppliers"))
	_, err := owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO purchase.suppliers (id, tenant_id, name, kind, state_code, is_active, version, created_at, updated_at, created_by_membership_id)
	   SELECT md5('jwdsup' || g)::uuid, md5('jwd0')::uuid, 'Job worker ' || g, 'other', '27', true, 0, now(), now(), gen_random_uuid() FROM generate_series(0, 19) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO purchase.jobwork_challans (id, tenant_id, number_seq, job_worker_id, challan_date, state,
	        lines, total_value_paise, version, created_at, updated_at, created_by_membership_id)
	   SELECT gen_random_uuid(), md5('jwd0')::uuid, g, md5('jwdsup' || g % 20)::uuid, current_date - g % 700,
	          CASE WHEN g % 10 = 0 THEN 'open' ELSE 'closed' END, '[]'::jsonb, 100, 0, now(), now(), gen_random_uuid()
	   FROM generate_series(1, 5000) g`)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, suppliers, "purchase.suppliers")   // and analysed
	pgtest.SeedTail(t, owner, tail, "purchase.jobwork_challans") // and analysed

	tid := tail.Like
	st := pgtest.ShippedStatement(t, "sql/jobwork.sql", "ChallanReturnAlertRows")
	args := st.Args(t, nil, map[string]any{"tenant_id": tid, "sent_by": time.Now().UTC().AddDate(0, 0, -335)})
	for mode, plan := range st.PlanBoth(t, purchasePool(t), tid, args...) {
		require.Contains(t, pgtest.IndexNames(plan), "idx_purchase_jw_tenant_open_date", "%s:\n%s", mode, plan)
		pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
			if n.Relation == "jobwork_challans" {
				require.NotEqual(t, "Seq Scan", n.NodeType, "%s:\n%s", mode, plan)
			}
		})
	}
}

func TestMigration_JobWorkAlertChecks(t *testing.T) {
	owner := ownerConn(t)
	tx, err := owner.Begin(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })
	insert := func(kind string) error {
		_, err := tx.Exec(t.Context(), `INSERT INTO purchase.alert_emissions (tenant_id, kind, subject_id, emission_key, emitted_on)
		   VALUES (gen_random_uuid(), $1, gen_random_uuid(), 'soon:2026-12-30', current_date)`, kind)
		return err
	}
	require.NoError(t, insert("job_work_return_due"))
	require.ErrorContains(t, insert("job_work_something"), "alert_emissions_kind_check")
}
