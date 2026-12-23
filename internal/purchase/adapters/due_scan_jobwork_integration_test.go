//go:build integration

// arch-test:no-timeout-needed — bounded by the go test -timeout of the integration run.
// arch-test:sql-contract — the job-work return scan: which challans it reads, through which index, and the ledger's CHECK.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	ownerseed "github.com/leadkart/leadkart-go/internal/common/pgtest/ownerseed/db"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/jobs"
)

func ownerConn(t *testing.T) *pgx.Conn {
	t.Helper()
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(t.Context())) })
	return owner
}

func TestScan_ClosedChallanNeverAlerts(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	owner := ownerConn(t)
	tid := uuid.MustParse(b.tid.String())
	now := time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC)
	add := func(seq int, sent, state string) uuid.UUID {
		id := uuid.New()
		day, err := time.Parse(time.DateOnly, sent)
		require.NoError(t, err)
		err = ownerseed.New(owner).InsertJobWorkChallan(t.Context(), ownerseed.InsertJobWorkChallanParams{
			ID: id.String(), TenantID: tid.String(), NumberSeq: int64(seq), JobWorkerID: b.supplier.String(),
			ChallanDate: pgtype.Date{Time: day, Valid: true}, State: state})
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
	t.Parallel()
	ctx := t.Context()
	const seed = "jwd"
	owner := ownerConn(t)
	tail := pgtest.Tail{Seed: seed, From: 1, To: 3000, Each: 4, Like: pgtest.Company(seed, 0)}
	// The job workers exist, as the FK requires. Without them the planner reads other tests' suppliers, sees almost no overlap
	// with the challans' job_worker_id and costs a merge join that stops early, which hides the by-date index.
	suppliers := tail
	suppliers.Each = 20
	seeds := ownerseed.New(owner)
	require.NoError(t, seeds.SetSessionReplicaRole(ctx))
	require.NoError(t, seeds.SeedJobWorkers(ctx))
	require.NoError(t, seeds.SeedChallansOfOneCompany(ctx))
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
	t.Parallel()
	owner := ownerConn(t)
	tx, err := owner.Begin(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })
	insert := func(kind string) error {
		err := ownerseed.New(tx).InsertAlertEmissionOfKind(t.Context(), kind)
		return err
	}
	require.NoError(t, insert("job_work_return_due"))
	require.ErrorContains(t, insert("job_work_something"), "alert_emissions_kind_check")
}
