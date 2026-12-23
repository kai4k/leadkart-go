//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer, whose startup
// is bounded in TestMain.

package adapters_test

import (
	"context"
	"regexp"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	ownerseed "github.com/leadkart/leadkart-go/internal/common/pgtest/ownerseed/db"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
)

// postImport posts one customer's openings under the import: an opening credit of 1,000 (a difference) when withCredit, and bills.
func postImport(t *testing.T, repo *adapters.OpeningReceivableRepository, tid tenancy.ID, importID, lead string, withCredit bool, bills ...int64) (credit openingreceivable.ID,
	billIDs []openingreceivable.ID) {
	t.Helper()
	rs := []*openingreceivable.OpeningReceivable{}
	add := func(kind openingreceivable.Kind, number, bill string, open int64) openingreceivable.ID {
		due := date(t, bill)
		o, err := openingreceivable.New(openingreceivable.NewInput{ID: openingreceivable.ID(uuid.NewString()), TenantID: tid, CustomerLeadID: lead,
			Kind: kind, Number: number, BillDate: due.AddDate(0, 0, -30), DueOn: due, TermsDays: 30, OpenPaise: open, ImportID: importID,
			Actor: memberid.ID(uuid.NewString()), Now: nowUTC()})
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
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewOpeningReceivableRepository(pool, tx)
	reader := adapters.NewImportCredits(pool, tx)
	tid := tenancy.ID(uuid.NewString())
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
	_, err = reader.ImportDocuments(t.Context(), tenancy.ID(uuid.NewString()), mine)
	require.ErrorIs(t, err, settlement.ErrImportNotFound, "another company's import id is not found")
}

// invoiceReceivableOf gives the customer a LeadKart invoice's receivable owing 500 (the projection's invoice row), the
// kind of document an import's proposal must never read.
func invoiceReceivableOf(t *testing.T, tid tenancy.ID, lead string) {
	t.Helper()
	_, q := replicaOwner(t)
	require.NoError(t, q.OrdersIZSeedInvoiceReceivable(t.Context(), ownerseed.OrdersIZSeedInvoiceReceivableParams{TenantID: tid.String(), CustomerLeadID: lead}))
	t.Cleanup(func() { _ = q.OrdersIZDeleteReceivablesOfTenant(context.WithoutCancel(t.Context()), tid.String()) })
}

var importGateTables = []string{"orders.opening_receivables", "orders.receivables"}

// seedImportGate seeds 5 companies of 3 imports each, 600 customers an import: per customer an opening credit (on
// account, -1,000) and two bills, with their receivables (27,000 of each), then a tail of 5,000 small companies.
func seedImportGate(t *testing.T, seed string) (*pgx.Conn, string) {
	t.Helper()
	ctx := t.Context()
	owner, q := replicaOwner(t)
	tail := pgtest.Tail{Seed: seed, From: 5, To: 5004, Each: 1, Like: pgtest.Company(seed, 0)}
	require.NoError(t, q.OrdersIZSeedImportOpenings(ctx, seed))
	require.NoError(t, q.OrdersIZSeedImportReceivables(ctx, seed))
	pgtest.Analyze(t, owner, importGateTables...)
	pgtest.SeedTail(t, owner, tail, importGateTables...) // and analysed
	return owner, pgtest.Company(seed, 0)
}

// The import's reads walk their own index to the import's rows under a custom and a generic plan: ImportCreditDocuments
// idx_orders_opening_receivables_import, fixing the company and the import, with no Sort (the statement has no ORDER BY:
// the caller groups what it reads), then
// each opening's receivable by the projection's key; ImportPartyCreditDocuments the customer's own index
// (idx_orders_opening_receivables_customer), never the import. No Seq Scan.
func TestImportCreditDocuments_UsesTheImportIndexUnderCustomAndGenericPlans(t *testing.T) {
	t.Parallel()
	const seed = "icd"
	owner, tid := seedImportGate(t, seed)
	importID, party := md5UUID(seed, "imp0-0"), md5UUID(seed, "c0-7")
	n, err := ownerseed.New(owner).OrdersIZCountImportOpenings(t.Context(), ownerseed.OrdersIZCountImportOpeningsParams{TenantID: tid, ImportID: importID})
	require.NoError(t, err)
	require.EqualValues(t, 1800, n, "an import is 600 customers of three openings")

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
