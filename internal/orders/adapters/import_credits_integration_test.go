//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer, whose startup
// is bounded in TestMain.
// arch-test:raw-sql-justified — the plan gate seeds 27,000 openings and their receivables in one statement each as the
// schema owner (foreign keys off: the plan, not the document graph, is under test), plans the SHIPPED statement text
// and gives every row back; the isolation test inserts one LeadKart invoice's receivable the same way.

package adapters_test

import (
	"regexp"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
)

// postImport posts one customer's openings under the import: an opening credit of 1,000 (a difference) when withCredit, and bills.
func postImport(t *testing.T, repo *adapters.OpeningReceivableRepository, tid tenant.ID, importID, lead string, withCredit bool, bills ...int64) (credit openingreceivable.ID,
	billIDs []openingreceivable.ID) {
	t.Helper()
	rs := []*openingreceivable.OpeningReceivable{}
	add := func(kind openingreceivable.Kind, number, bill string, open int64) openingreceivable.ID {
		due := date(t, bill)
		o, err := openingreceivable.New(openingreceivable.NewInput{ID: openingreceivable.ID(uuid.NewString()), TenantID: tid, CustomerLeadID: lead,
			Kind: kind, Number: number, BillDate: due.AddDate(0, 0, -30), DueOn: due, TermsDays: 30, OpenPaise: open, ImportID: importID,
			Actor: membership.ID(uuid.NewString()), Now: nowUTC()})
		require.NoError(t, err)
		rs = append(rs, o)
		return o.ID()
	}
	if withCredit {
		credit = add(openingreceivable.KindDifference, "", "2026-06-01", -1_000)
	}
	for i, b := range bills {
		billIDs = append(billIDs, add(openingreceivable.KindBill, "B-"+string(rune('A'+i))+importID[:4], "2026-0"+string(rune('3'+i))+"-10", b))
	}
	require.NoError(t, repo.AddMany(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), tid, rs))
	return credit, billIDs
}

// The reader answers the import it is asked about and nothing else: another import's credit and a LeadKart invoice of
// the same customer are not read; a paid bill is not read; an import nobody posted is settlement.ErrImportNotFound; the
// party read answers the one customer.
func TestImportCreditDocuments_ReadsOnlyThisImport(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewOpeningReceivableRepository(pool, tx)
	reader := adapters.NewImportCredits(pool, tx)
	tid := tenant.ID(uuid.NewString())
	mine, other := uuid.NewString(), uuid.NewString()
	lead, lead2 := uuid.NewString(), uuid.NewString()

	credit, bills := postImport(t, repo, tid, mine, lead, true, 600, 800)
	postImport(t, repo, tid, mine, lead2, true, 300)
	postImport(t, repo, tid, other, lead, false, 999)           // the same customer, another import (its bill is no credit of this one)
	postImport(t, repo, tid, other, uuid.NewString(), true, 50) // and another import's credit of another customer
	invoiceReceivableOf(t, tid, lead)                           // and a LeadKart invoice of the customer

	docs, err := reader.ImportDocuments(t.Context(), tid, mine)
	require.NoError(t, err)
	var got []string
	for _, d := range docs {
		got = append(got, d.ID)
		require.Contains(t, []string{lead, lead2}, d.PartyID)
	}
	require.Len(t, docs, 5, "the customer's credit and two bills, the second customer's credit and bill: %v", got)
	for _, id := range []openingreceivable.ID{credit, bills[0], bills[1]} {
		require.Contains(t, got, id.String())
	}
	for _, d := range docs {
		if d.ID == credit.String() {
			require.Equal(t, int64(-1_000), d.OutstandingPaise)
			require.True(t, d.MayTakeCredit, "a difference may be a bill when it owes")
		}
	}

	party, err := reader.ImportPartyDocuments(t.Context(), tid, mine, lead2)
	require.NoError(t, err)
	require.Len(t, party, 2)
	for _, d := range party {
		require.Equal(t, lead2, d.PartyID)
	}

	_, err = reader.ImportDocuments(t.Context(), tid, uuid.NewString())
	require.ErrorIs(t, err, settlement.ErrImportNotFound)
	_, err = reader.ImportDocuments(t.Context(), tenant.ID(uuid.NewString()), mine)
	require.ErrorIs(t, err, settlement.ErrImportNotFound, "another company's import id is not found")
}

// invoiceReceivableOf gives the customer a LeadKart invoice's receivable owing 500 (the projection's invoice row), the
// kind of document an import's proposal must never read.
func invoiceReceivableOf(t *testing.T, tid tenant.ID, lead string) {
	t.Helper()
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	require.NoError(t, err)
	defer func() { _ = owner.Close(t.Context()) }()
	_, err = owner.Exec(t.Context(), `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(t.Context(), `INSERT INTO orders.receivables (tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at, billed_paise,
	        received_paise, credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
	   VALUES ($1, gen_random_uuid(), gen_random_uuid(), $2, 'INV/1', now(), 500, 0, 0, 500, now(), gen_random_uuid(), current_date)`, tid.String(), lead)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = owner.Exec(t.Context(), `DELETE FROM orders.receivables WHERE tenant_id = $1`, tid.String())
	})
}

var importGateTables = []string{"orders.opening_receivables", "orders.receivables"}

// seedImportGate seeds 5 companies of 3 imports each, 600 customers an import: per customer an opening credit (on
// account, -1,000) and two bills, with their receivables (27,000 of each), then a tail of 5,000 small companies.
func seedImportGate(t *testing.T, seed string) (*pgx.Conn, string) {
	t.Helper()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(ctx) })
	tail := pgtest.Tail{Seed: seed, From: 5, To: 5004, Each: 1, Like: pgtest.Company(seed, 0)}
	var give []pgtest.Rows
	for _, table := range importGateTables {
		give = append(give, pgtest.Rows{Table: table, Where: `tenant_id IN (SELECT md5($1::text || g)::uuid FROM generate_series(0, 4) g)`, Args: []any{seed}},
			tail.Rows(table))
	}
	sharedPG.GiveBack(t, give...)
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	const rows = `(SELECT g, g % 3 AS m, (g / 3) % 600 AS j, (g / 1800) % 3 AS i, g / 5400 AS k FROM generate_series(0, 26999) g) s`
	for _, stmt := range []string{
		`INSERT INTO orders.opening_receivables (id, tenant_id, customer_lead_id, kind, number, bill_date, due_on, terms_days, open_paise, import_id,
		        created_at, created_by_membership_id)
		   SELECT md5($1::text || 'op' || s.g)::uuid, md5($1::text || s.k)::uuid, md5($1::text || 'c' || s.k || '-' || s.j)::uuid,
		          CASE WHEN s.m = 0 THEN 'on_account' ELSE 'bill' END, CASE WHEN s.m = 0 THEN 'OA-' ELSE 'B-' END || s.g,
		          current_date - 200 + s.m, current_date - 200 + s.m + CASE WHEN s.m = 0 THEN 0 ELSE 30 END, CASE WHEN s.m = 0 THEN 0 ELSE 30 END,
		          CASE WHEN s.m = 0 THEN -1000 ELSE 600 END, md5($1::text || 'imp' || s.k || '-' || s.i)::uuid, now(), gen_random_uuid()
		   FROM ` + rows,
		`INSERT INTO orders.receivables (tenant_id, opening_receivable_id, customer_lead_id, invoice_number, issued_at, billed_paise, received_paise,
		        credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
		   SELECT md5($1::text || s.k)::uuid, md5($1::text || 'op' || s.g)::uuid, md5($1::text || 'c' || s.k || '-' || s.j)::uuid,
		          CASE WHEN s.m = 0 THEN 'OA-' ELSE 'B-' END || s.g, now(), CASE WHEN s.m = 0 THEN -1000 ELSE 600 END, 0, 0,
		          CASE WHEN s.m = 0 THEN -1000 ELSE 600 END, now(), gen_random_uuid(), current_date - 170 + s.m
		   FROM ` + rows,
	} {
		_, err := owner.Exec(ctx, stmt, seed)
		require.NoError(t, err)
	}
	for _, table := range importGateTables {
		_, err := owner.Exec(ctx, `ANALYZE `+table)
		require.NoError(t, err)
	}
	pgtest.SeedTail(t, owner, tail, importGateTables...) // and analysed
	return owner, pgtest.Company(seed, 0)
}

// The import's reads walk their own index to the import's rows under a custom and a generic plan: ImportCreditDocuments
// idx_orders_opening_receivables_import, fixing the company and the import, with no Sort (the statement has no ORDER BY:
// the caller groups what it reads), then
// each opening's receivable by the projection's key; ImportPartyCreditDocuments the customer's own index
// (idx_orders_opening_receivables_customer), never the import. No Seq Scan.
func TestImportCreditDocuments_UsesTheImportIndexUnderCustomAndGenericPlans(t *testing.T) {
	const seed = "icd"
	owner, tid := seedImportGate(t, seed)
	var importID, party string
	require.NoError(t, owner.QueryRow(t.Context(), `SELECT md5($1::text || 'imp0-0')::uuid::text, md5($1::text || 'c0-7')::uuid::text`, seed).Scan(&importID, &party))
	var n int
	require.NoError(t, owner.QueryRow(t.Context(), `SELECT count(*) FROM orders.opening_receivables WHERE tenant_id = $1 AND import_id = $2`, tid, importID).Scan(&n))
	require.Equal(t, 1800, n, "an import is 600 customers of three openings")

	// the projection's key (tenant_id, document_kind, document_id), its kind a cast varchar the key probe matcher does not read
	pkCond := regexp.MustCompile(`\btenant_id = .*\(document_kind\)::text = [^A].*\bdocument_id = [^A]`)
	for _, tc := range []struct {
		name, index string
		args        map[string]any
		cond        *regexp.Regexp
	}{
		{"ImportCreditDocuments", "idx_orders_opening_receivables_import", map[string]any{"tenant_id": tid, "import_id": importID},
			regexp.MustCompile(`\btenant_id = .*\bimport_id = `)},
		{"ImportPartyCreditDocuments", "idx_orders_opening_receivables_customer", map[string]any{"tenant_id": tid, "customer_lead_id": party},
			regexp.MustCompile(`\btenant_id = .*\bcustomer_lead_id = `)},
		{"ImportHasOpenings", "idx_orders_opening_receivables_import", map[string]any{"tenant_id": tid, "import_id": importID},
			regexp.MustCompile(`\btenant_id = .*\bimport_id = `)},
	} {
		st := pgtest.ShippedStatement(t, "sql/import_credits.sql", tc.name)
		for mode, plan := range st.PlanBoth(t, ordersPool(t), tid, st.Args(t, nil, tc.args)...) {
			what := tc.name + " " + mode
			for _, name := range pgtest.IndexNames(plan) {
				require.True(t, slices.Contains([]string{tc.index, "receivables_pkey"}, name), "%s reads %s:\n%s", what, name, plan)
			}
			walked := 0
			pgtest.ParsePlan(t, plan).Walk(func(node pgtest.PlanNode) {
				require.NotContains(t, []string{"Seq Scan", "Sort", "Incremental Sort"}, node.NodeType, "%s: %s of %s:\n%s", what, node.NodeType, node.Relation, plan)
				switch node.IndexName {
				case tc.index:
					walked++
					require.Regexp(t, tc.cond, node.IndexCond, "%s walks %s without fixing its company and key:\n%s", what, tc.index, plan)
				case "receivables_pkey":
					require.Regexp(t, pkCond, node.IndexCond, "%s probes a receivable without fixing its key:\n%s", what, plan)
				}
			})
			require.Positive(t, walked, "%s never walks %s:\n%s", what, tc.index, plan)
		}
	}
}
