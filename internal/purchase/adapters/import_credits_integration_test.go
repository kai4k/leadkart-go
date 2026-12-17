//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer, whose startup
// is bounded in TestMain.
// arch-test:raw-sql-justified — the plan gate seeds 27,000 opening payables in one statement as the schema owner
// (foreign keys off: the plan, not the document graph, is under test), plans the SHIPPED statement text and gives
// every row back.

package adapters_test

import (
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// postImported posts one supplier's openings under the import: an opening difference credit of 1,000 when withCredit,
// and bills; it returns the credit's and the bills' ids.
func (b openingBooks) postImported(sup supplier.ID, importID string, withCredit bool, bills ...int64) (credit openingpayable.ID, billIDs []openingpayable.ID) {
	b.t.Helper()
	var os []*openingpayable.OpeningPayable
	add := func(kind openingpayable.Kind, number, due string, open int64) openingpayable.ID {
		dueOn, err := time.Parse(time.DateOnly, due)
		require.NoError(b.t, err)
		o, err := openingpayable.New(openingpayable.NewInput{ID: openingpayable.ID(ids.NewV7().String()), TenantID: b.tid, SupplierID: sup.String(),
			Kind: kind, Number: number, BillDate: dueOn.AddDate(0, 0, -30), DueOn: dueOn, TermsDays: 30, OpenPaise: open, ImportID: importID,
			Actor: b.actor, Now: time.Now().UTC()})
		require.NoError(b.t, err)
		os = append(os, o)
		return o.ID()
	}
	if withCredit {
		credit = add(openingpayable.KindDifference, "", "2026-06-01", -1_000)
	}
	for i, amount := range bills {
		billIDs = append(billIDs, add(openingpayable.KindBill, "B-"+string(rune('A'+i))+importID[:4], "2026-0"+string(rune('3'+i))+"-10", amount))
	}
	require.NoError(b.t, b.openings.AddMany(b.t.Context(), b.tid, os))
	return credit, billIDs
}

// The reader answers the import it is asked about and nothing else: another import's bills and another supplier's
// credit are not read; a paid bill is not read; an import nobody posted is settlement.ErrImportNotFound; the party read
// answers the one supplier.
func TestPurchaseImportCreditDocuments_ReadsOnlyThisImport(t *testing.T) {
	b := newOpeningBooks(t)
	reader := adapters.NewImportCredits(purchasePool(t), b.tx)
	mine, other := uuid.NewString(), uuid.NewString()
	sup2 := b.newSupplier()

	credit, bills := b.postImported(b.supplier, mine, true, 600, 800)
	b.postImported(sup2, mine, true, 300)
	b.postImported(b.supplier, other, false, 999) // the same supplier, another import
	b.postImported(b.newSupplier(), other, true, 50)

	docs, err := reader.ImportDocuments(t.Context(), b.tid, mine)
	require.NoError(t, err)
	var got []string
	for _, d := range docs {
		got = append(got, d.ID)
		require.Contains(t, []string{b.supplier.String(), sup2.String()}, d.PartyID)
	}
	require.Len(t, docs, 5, "the supplier's credit and two bills, the second supplier's credit and bill: %v", got)
	for _, id := range []openingpayable.ID{credit, bills[0], bills[1]} {
		require.Contains(t, got, id.String())
	}
	for _, d := range docs {
		if d.ID == credit.String() {
			require.Equal(t, int64(-1_000), d.OutstandingPaise)
		}
	}

	party, err := reader.ImportPartyDocuments(t.Context(), b.tid, mine, sup2.String())
	require.NoError(t, err)
	require.Len(t, party, 2)
	for _, d := range party {
		require.Equal(t, sup2.String(), d.PartyID)
	}

	_, err = reader.ImportDocuments(t.Context(), b.tid, uuid.NewString())
	require.ErrorIs(t, err, settlement.ErrImportNotFound)
	stranger := newOpeningBooks(t)
	_, err = reader.ImportDocuments(t.Context(), stranger.tid, mine)
	require.ErrorIs(t, err, settlement.ErrImportNotFound, "another company's import id is not found")
}

// seedPurchaseImportGate seeds 5 companies of 3 imports each, 600 suppliers an import: per supplier an on-account
// payment (-1,000) and two bills (27,000 opening payables), then a tail of 5,000 small companies.
func seedPurchaseImportGate(t *testing.T, seed string) (*pgx.Conn, string) {
	t.Helper()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(ctx) })
	tail := pgtest.Tail{Seed: seed, From: 5, To: 5004, Each: 1, Like: pgtest.Company(seed, 0)}
	sharedPG.GiveBack(t, creditGateRows(seed, tail, "purchase.opening_payables")...)
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO purchase.opening_payables (id, tenant_id, supplier_id, kind, number, bill_date, due_on, terms_days, open_paise,
	        paid_paise, outstanding_paise, import_id, version, created_at, created_by_membership_id, updated_at)
	   SELECT md5($1::text || 'op' || s.g)::uuid, md5($1::text || s.k)::uuid, md5($1::text || 'c' || s.k || '-' || s.j)::uuid,
	          CASE WHEN s.m = 0 THEN 'on_account' ELSE 'bill' END, CASE WHEN s.m = 0 THEN 'OA-' ELSE 'B-' END || s.g,
	          current_date - 200 + s.m, current_date - 200 + s.m + CASE WHEN s.m = 0 THEN 0 ELSE 30 END, CASE WHEN s.m = 0 THEN 0 ELSE 30 END,
	          CASE WHEN s.m = 0 THEN -1000 ELSE 600 END, 0, CASE WHEN s.m = 0 THEN -1000 ELSE 600 END,
	          md5($1::text || 'imp' || s.k || '-' || s.i)::uuid, 0, now(), gen_random_uuid(), now()
	   FROM (SELECT g, g % 3 AS m, (g / 3) % 600 AS j, (g / 1800) % 3 AS i, g / 5400 AS k FROM generate_series(0, 26999) g) s`, seed)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE purchase.opening_payables`)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, tail, "purchase.opening_payables") // and analysed
	return owner, pgtest.Company(seed, 0)
}

// The import's reads walk an index fixing the company and the key under a custom and a generic plan:
// ImportCreditDocuments and ImportHasOpenings idx_purchase_opening_payables_import (company and import),
// ImportPartyCreditDocuments one of the supplier indexes (company and supplier), never the import's. No Seq Scan, no Sort.
func TestPurchaseImportCreditDocuments_UsesTheImportIndexUnderCustomAndGenericPlans(t *testing.T) {
	const seed = "picd"
	owner, tid := seedPurchaseImportGate(t, seed)
	var importID, party string
	require.NoError(t, owner.QueryRow(t.Context(), `SELECT md5($1::text || 'imp0-0')::uuid::text, md5($1::text || 'c0-7')::uuid::text`, seed).Scan(&importID, &party))
	var n int
	require.NoError(t, owner.QueryRow(t.Context(), `SELECT count(*) FROM purchase.opening_payables WHERE tenant_id = $1 AND import_id = $2`, tid, importID).Scan(&n))
	require.Equal(t, 1800, n, "an import is 600 suppliers of three openings")

	for _, tc := range []struct {
		name  string
		allow []string
		args  map[string]any
		cond  *regexp.Regexp
	}{
		{"ImportCreditDocuments", []string{"idx_purchase_opening_payables_import"}, map[string]any{"tenant_id": tid, "import_id": importID},
			regexp.MustCompile(`\btenant_id = .*\bimport_id = `)},
		{"ImportPartyCreditDocuments", []string{"idx_purchase_opening_payables_supplier", "idx_purchase_opening_payables_supplier_payables",
			"idx_purchase_opening_payables_supplier_unnumbered"}, map[string]any{"tenant_id": tid, "supplier_id": party},
			regexp.MustCompile(`\btenant_id = .*\bsupplier_id = `)},
		{"ImportHasOpenings", []string{"idx_purchase_opening_payables_import"}, map[string]any{"tenant_id": tid, "import_id": importID},
			regexp.MustCompile(`\btenant_id = .*\bimport_id = `)},
	} {
		st := pgtest.ShippedStatement(t, "sql/import_credits.sql", tc.name)
		for mode, plan := range st.PlanBoth(t, purchasePool(t), tid, st.Args(t, nil, tc.args)...) {
			what := tc.name + " " + mode
			names := pgtest.IndexNames(plan)
			require.NotEmpty(t, names, "%s reads no index:\n%s", what, plan)
			for _, name := range names {
				require.True(t, slices.Contains(tc.allow, name), "%s reads %s:\n%s", what, name, plan)
			}
			pgtest.ParsePlan(t, plan).Walk(func(node pgtest.PlanNode) {
				require.NotContains(t, []string{"Seq Scan", "Sort", "Incremental Sort"}, node.NodeType, "%s: %s of %s:\n%s", what, node.NodeType, node.Relation, plan)
				if node.IndexName != "" {
					require.Regexp(t, tc.cond, node.IndexCond, "%s walks %s without fixing its company and key:\n%s", what, node.IndexName, plan)
				}
			})
		}
	}
}
