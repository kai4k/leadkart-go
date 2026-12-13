package command_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
)

// chunk lands rs as one chunk of the import, assuming what earlier chunks of it took.
func (b *billsImport) chunk(t *testing.T, dry bool, taken map[string]string, rs ...command.ImportOpeningReceivableRow) bulkimport.LandingResult {
	t.Helper()
	res, err := b.h.Handle(t.Context(), command.ImportOpeningReceivablesCommand{
		TenantID: custTenant, Actor: bulkimport.Actor{MembershipID: custActor}, CommandID: custCommand,
		Request: bulkimport.LandingRequest[command.ImportOpeningReceivableRow]{DryRun: dry, ImportID: b.importID, FileName: "open-bills.xlsx",
			AssumeTaken: taken, Rows: rs},
	})
	require.NoError(t, err)
	return res
}

// A bill that lands takes its natural key (customer, number, date); a difference its customer's one entry.
func TestImportOpeningReceivables_ALandedRowTakesItsNaturalKey(t *testing.T) {
	t.Parallel()
	for _, dry := range []bool{true, false} {
		b := newBillsImport(t)
		res := b.chunk(t, dry, nil, aBill("B1"), billRow("D1", customer("C1"), entry("Opening difference"), billDate("2026-12-09"), open("-250")),
			aBill("B1#2", number("INV-B1")))
		require.Equal(t, []string{bulkimport.TakenValue("bill_number", "C1", "bill", "INV-B1", "2026-04-10")}, res.Rows[0].Takes, "dry run %v", dry)
		require.Equal(t, []string{bulkimport.TakenValue("entry", "C1", "difference")}, res.Rows[1].Takes, "dry run %v", dry)
		require.Empty(t, res.Rows[2].Takes, "to fix")
	}
}

// A bill an earlier chunk of the import took clashes with that chunk's row on the dry run (nothing posted)
// and on the commit (which names the posted record too): the same state and ref.
func TestImportOpeningReceivables_ABillAnEarlierChunkTookNamesItsRow(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	taken := map[string]string{bulkimport.TakenValue("bill_number", "C1", "bill", "INV-B1", "2026-04-10"): "B1"}
	want := &bulkimport.Ref{Kind: bulkimport.KindOpeningReceivables, SourceKey: "B1"}

	dry := b.chunk(t, true, taken, aBill("B1#2", number("INV-B1")), aBill("B2"))
	require.Equal(t, []bulkimport.State{"to_fix", "created"}, states(dry))
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "bill_number", Ref: want}}, dry.Rows[0].Reasons)

	first := commit(t, b, rows(aBill("B1")))
	res := b.chunk(t, false, taken, aBill("B1#2", number("INV-B1")), aBill("B2"))
	require.Equal(t, states(dry), states(res))
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "bill_number", Ref: want, RecordID: first.Rows[0].ID}}, res.Rows[0].Reasons)
}

// On a commit the record decides: a bill assume_taken names that nothing posted clashes with nothing.
func TestImportOpeningReceivables_ACommitClashesOnlyWithAPostedBill(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	res := b.chunk(t, false, map[string]string{bulkimport.TakenValue("bill_number", "C1", "bill", "INV-B1", "2026-04-10"): "B1"},
		aBill("B1#2", number("INV-B1")))
	require.Equal(t, []bulkimport.State{"created"}, states(res))
}

// A commit names an earlier chunk's row only when the bill posted under the key is the one THIS import
// posted under that row's key: another import's claim of B1 names the posted bill alone (owner ruling, lane DR
// fix round 1).
func TestImportOpeningReceivables_ACommitNeverTrustsAForgedRow(t *testing.T) {
	t.Parallel()
	b := newBillsImport(t)
	first := commit(t, b, rows(aBill("B1")))
	other := *b
	other.importID = uuid.New()
	res := other.chunk(t, false, map[string]string{bulkimport.TakenValue("bill_number", "C1", "bill", "INV-B1", "2026-04-10"): "B1"},
		aBill("B1#2", number("INV-B1")))
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "bill_number", RecordID: first.Rows[0].ID}}, res.Rows[0].Reasons)
}
