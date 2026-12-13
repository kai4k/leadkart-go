package command_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
)

// Owner 2026-12-14: a row lands when it can, incomplete, with its gaps; it is held only when landing it
// would corrupt data. MARG's "no batch" row holds real stock: it lands without its number, its stock counts,
// and it takes no natural key, so two of one product both land (each keyed by its source key).
func TestImportBatches_ARowWithoutABatchNumberLandsIncompleteWithItsStock(t *testing.T) {
	t.Parallel()
	w := newBatchWorld(t)
	res := w.commit(t,
		batchRow("1001||2027-03|120.50", "1001", "", printed, stock("40")),
		batchRow("1001||2027-06|99.00", "1001", "  ", printed, stock("9")),
		batchRow("B3", "1001", "NB3", printed))
	for i := range 2 {
		require.Equal(t, bulkimport.StateIncomplete, res.Rows[i].State, "row %d", i)
		require.Equal(t, []string{"batch_number"}, fieldsOf(res.Rows[i]))
		require.Empty(t, res.Rows[i].Reasons)
		require.Empty(t, res.Rows[i].Takes, "a batch without a number takes no natural key")
	}
	require.Equal(t, bulkimport.StateCreated, res.Rows[2].State)
	first := w.stored(t, res.Rows[0].ID)
	require.False(t, first.HasBatchNumber())
	require.Equal(t, int64(40), first.QuantityOnHand(), "its stock counts")
	require.Len(t, w.movementsOf(res.Rows[0].ID), 1)
	require.Equal(t, int64(9), w.stored(t, res.Rows[1].ID).QuantityOnHand())
	require.Empty(t, heldKeys(chunkFacts(t, w.events.got[0])))
}

// The dry run answers a numberless row as the commit lands it, and a later chunk's numberless row of the
// same product never clashes with it (no assume_taken value is taken).
func TestImportBatches_ADryRunOfNumberlessRowsAnswersAsTheCommit(t *testing.T) {
	t.Parallel()
	w := newBatchWorld(t)
	imp := uuid.New()
	dry := w.chunk(t, imp, true, nil, nil, batchRow("K1", "1001", "", printed, stock("5")), batchRow("K2", "1001", "", printed))
	commit := w.chunk(t, imp, false, nil, nil, batchRow("K1", "1001", "", printed, stock("5")), batchRow("K2", "1001", "", printed))
	for i := range 2 {
		require.Equal(t, commit.Rows[i].State, dry.Rows[i].State)
		require.Equal(t, commit.Rows[i].MissingFields, dry.Rows[i].MissingFields)
		require.Equal(t, bulkimport.StateIncomplete, commit.Rows[i].State)
	}
	again := w.chunk(t, imp, false, nil, nil, batchRow("K3", "1001", "", printed))
	require.Equal(t, bulkimport.StateIncomplete, again.Rows[0].State, "a numberless batch never clashes with another")
}

// A numbered duplicate still clashes (an identity clash corrupts data): the rule applies to a number that
// is there.
func TestImportBatches_ANumberedDuplicateStillClashes(t *testing.T) {
	t.Parallel()
	w := newBatchWorld(t)
	res := w.commit(t, batchRow("B1", "1001", "NB1", printed), batchRow("B2", "1001", "NB1", printed))
	require.Equal(t, bulkimport.StateCreated, res.Rows[0].State)
	require.Equal(t, bulkimport.StateToFix, res.Rows[1].State)
	require.Equal(t, "clashes_with", res.Rows[1].Reasons[0].Code)
	require.Equal(t, "batch_number", res.Rows[1].Reasons[0].Field)
}

// A fractional opening stock (MARG holds 196.9 units) lands the batch with no stock, never rounded, and
// incomplete: the gap opening_stock keeps the value as imported until a movement counts the stock in, and a
// note quotes it (review I-1). Text that is not a number at all is still a wrong value, held.
func TestImportBatches_AFractionalStockLandsIncompleteWithNoStockAndANote(t *testing.T) {
	t.Parallel()
	w := newBatchWorld(t)
	res := w.commit(t,
		batchRow("B1", "1001", "NB1", printed, stock("196.9")),
		batchRow("B2", "1001", "NB2", printed, stock("ten")))
	require.Equal(t, bulkimport.StateIncomplete, res.Rows[0].State, "every printed field is there; the stock is the gap")
	require.Equal(t, []string{"opening_stock"}, fieldsOf(res.Rows[0]))
	require.Equal(t, []completeness.Note{{Field: "opening_stock", Code: "not_whole", Original: "196.9"}}, res.Rows[0].Notes)
	b := w.stored(t, res.Rows[0].ID)
	require.Equal(t, "196.9", b.OpeningStockPending())
	require.Zero(t, b.QuantityOnHand(), "never rounded")
	require.Empty(t, w.movementsOf(res.Rows[0].ID))
	require.Equal(t, bulkimport.StateToFix, res.Rows[1].State)
	require.Equal(t, []bulkimport.Reason{{Code: "invalid", Field: "opening_stock"}}, res.Rows[1].Reasons)

	dry := w.run(t, true, nil, batchRow("B9", "1001", "NB9", printed, stock("2.5")))
	require.Equal(t, []completeness.Note{{Field: "opening_stock", Code: "not_whole", Original: "2.5"}}, dry.Rows[0].Notes)
	require.Equal(t, bulkimport.StateIncomplete, dry.Rows[0].State, "the dry run answers what the commit lands")
}

// A numberless row is named by its source key in Triage (the inbox's label), so a held one is told apart
// from the others (review M-8).
func TestImportBatchRow_ANumberlessRowIsNamedByItsSourceKey(t *testing.T) {
	t.Parallel()
	require.Equal(t, "NB1", command.ImportBatchRow{Key: "B1", BatchNumber: " NB1 "}.Label())
	require.Equal(t, "P0001||2027-03|120.5", command.ImportBatchRow{Key: " P0001||2027-03|120.5 "}.Label())
	require.Equal(t, "batch", command.ImportBatchRow{}.Label())
}
