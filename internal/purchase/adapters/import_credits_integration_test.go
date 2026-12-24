//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer, whose startup
// is bounded in TestMain.

package adapters_test

import (
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	ownerseed "github.com/leadkart/leadkart-go/internal/common/pgtest/ownerseed/db"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	tsdb "github.com/leadkart/leadkart-go/internal/common/testsupport/db"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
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
	t.Parallel()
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
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(ctx) })
	tail := pgtest.Tail{Seed: seed, From: 5, To: 5004, Each: 1, Like: pgtest.Company(seed, 0)}
	seeds := ownerseed.New(owner)
	require.NoError(t, seeds.SetSessionReplicaRole(ctx))
	require.NoError(t, seeds.SeedOpeningPayables(ctx, seed))
	pgtest.Analyze(t, owner, "purchase.opening_payables")
	pgtest.SeedTail(t, owner, tail, "purchase.opening_payables") // and analysed
	return owner, pgtest.Company(seed, 0)
}

// The import's reads walk an index fixing the company and the key under a custom and a generic plan:
// ImportCreditDocuments and ImportHasOpenings idx_purchase_opening_payables_import (company and import),
// ImportPartyCreditDocuments one of the supplier indexes (company and supplier), never the import's. No Seq Scan, no Sort.
func TestPurchaseImportCreditDocuments_UsesTheImportIndexUnderCustomAndGenericPlans(t *testing.T) {
	t.Parallel()
	const seed = "picd"
	owner, tid := seedPurchaseImportGate(t, seed)
	seeds := ownerseed.New(owner)
	keys, err := seeds.OpeningPayableImportKeys(t.Context(), seed)
	require.NoError(t, err)
	importID, party := keys.ImportID, keys.SupplierID
	n, err := seeds.CountOpeningPayablesOfImport(t.Context(), ownerseed.CountOpeningPayablesOfImportParams{TenantID: tid, ImportID: importID})
	require.NoError(t, err)
	require.EqualValues(t, 1800, n, "an import is 600 suppliers of three openings")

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

// A credit of 101 paise against 101 bills of 1 is two batches. A trigger fails the second batch's insert: nothing of the
// first stays, the supplier is listed failed, and once the fault is gone the same fingerprint applies it in full.
func TestApplyImportCredits_AFailedSecondBatchLeavesNothingOfTheFirst(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx, pool, importID := t.Context(), purchasePool(t), uuid.NewString()
	var os []*openingpayable.OpeningPayable
	add := func(kind openingpayable.Kind, number string, open int64, on time.Time) {
		o, err := openingpayable.New(openingpayable.NewInput{ID: openingpayable.ID(ids.NewV7().String()), TenantID: b.tid, SupplierID: b.supplier.String(),
			Kind: kind, Number: number, BillDate: on, TermsDays: 30, OpenPaise: open, ImportID: importID, Actor: b.actor, Now: creditNow()})
		require.NoError(t, err)
		os = append(os, o)
	}
	first := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	add(openingpayable.KindDifference, "", -101, first)
	for i := range 101 { // ascending bill dates: the last is the youngest, so the one line of the second batch
		add(openingpayable.KindBill, "B-"+strconv.Itoa(1000+i), 1, first.AddDate(0, 0, i))
	}
	require.NoError(t, b.openings.AddMany(ctx, b.tid, os))
	outstanding := func() (sum int64) {
		for _, o := range os {
			got, err := b.openings.GetByID(ctx, b.tid, o.ID())
			require.NoError(t, err)
			sum += got.OutstandingPaise()
		}
		return sum
	}
	before := outstanding()

	imports, names := adapters.NewImportCredits(pool, b.tx), adapters.NewReader(pool, b.tx)
	preview, err := query.NewImportCreditPreviewHandler(imports, names).Handle(ctx, query.ImportCreditPreviewQuery{TenantID: b.tid, ImportID: importID, Today: creditDay})
	require.NoError(t, err)
	confirm := command.NewApplyImportCreditsHandler(b.applyCredit(b.tx), imports, names, slog.New(slog.DiscardHandler))
	cmd := command.ApplyImportCreditsCommand{TenantID: b.tid, ImportID: importID, Fingerprint: preview.Fingerprint,
		Author: creditapplication.Author{MembershipID: b.actor}, Today: creditDay}

	lastBill := os[len(os)-1].ID().String()
	fault := tsdb.New(ownerConn(t))
	require.NoError(t, fault.CreateFailTargetsTable(ctx))
	require.NoError(t, fault.CreateFailOnTargetFunction(ctx))
	require.NoError(t, fault.CreateFailOnTargetTriggerPurchase(ctx))
	require.NoError(t, fault.InsertFailTarget(ctx, &lastBill))

	res, err := confirm.Handle(ctx, cmd)
	require.NoError(t, err)
	require.Len(t, res.Skipped, 1)
	require.Equal(t, command.SkipFailed, res.Skipped[0].Reason)
	require.Zero(t, res.Applications)
	require.Equal(t, before, outstanding())
	require.Empty(t, creditEventsOf[integrationevents.CreditAppliedV1](t, b.tid))

	require.NoError(t, fault.ClearFailTargets(ctx))
	res, err = confirm.Handle(ctx, cmd)
	require.NoError(t, err)
	require.Equal(t, 101, res.Applications)
	require.Len(t, creditEventsOf[integrationevents.CreditAppliedV1](t, b.tid), 2, "one event a batch")
}

// A payment against one of the import's bills holds the supplier's money lock when the confirm arrives: the confirm
// queues, re-reads under the lock and skips the supplier as changed, so the credit is never overdrawn.
func TestApplyImportCredits_ARacingPaymentNeverOverdraws(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx, pool, importID := t.Context(), purchasePool(t), uuid.NewString()
	credit, bills := b.postImported(b.supplier, importID, true, 1_000)
	pay := b.paidAdvance(800)
	imports, names := adapters.NewImportCredits(pool, b.tx), adapters.NewReader(pool, b.tx)
	preview, err := query.NewImportCreditPreviewHandler(imports, names).Handle(ctx, query.ImportCreditPreviewQuery{TenantID: b.tid, ImportID: importID, Today: creditDay})
	require.NoError(t, err)

	holder, release, paid := make(chan uint32, 1), make(chan struct{}), make(chan error, 1)
	go func() {
		paid <- b.applyCredit(holdingUoW{tx: b.tx, holder: holder, release: release}).Handle(ctx,
			b.applyPayment(pay, creditapplication.Line{TargetKind: creditapplication.TargetOpening, TargetID: bills[0].String(), AmountPaise: 800}))
	}()
	pid := <-holder
	proceeded, done := make(chan struct{}), make(chan command.ApplyImportCreditsResult, 1)
	go func() {
		res, err := command.NewApplyImportCreditsHandler(b.applyCredit(b.tx), imports, names, slog.New(slog.DiscardHandler)).
			Handle(ctx, command.ApplyImportCreditsCommand{TenantID: b.tid, ImportID: importID, Fingerprint: preview.Fingerprint,
				Author: creditapplication.Author{MembershipID: b.actor}, Today: creditDay})
		assert.NoError(t, err)
		close(proceeded)
		done <- res
	}()
	queued := pgtest.RequireQueued(ctx, sharedPG.OwnerDSN(t), queuedOnMoneyLock, pid, proceeded)
	close(release)
	errPaid, res := <-paid, <-done

	require.NoError(t, queued, "the confirm must queue on the supplier's money lock")
	require.NoError(t, errPaid)
	require.Len(t, res.Skipped, 1)
	require.Equal(t, command.SkipChanged, res.Skipped[0].Reason)
	bill, err := b.openings.GetByID(ctx, b.tid, bills[0])
	require.NoError(t, err)
	advance, err := b.openings.GetByID(ctx, b.tid, credit)
	require.NoError(t, err)
	require.Equal(t, int64(200), bill.OutstandingPaise())
	require.Equal(t, int64(-1_000), advance.OutstandingPaise(), "the credit is untouched")
}
