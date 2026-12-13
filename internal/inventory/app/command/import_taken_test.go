package command_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
)

// The unique values earlier chunks of an import took (assume_taken) clash like an earlier row of the chunk:
// the dry run, which landed nothing, and the commit, which finds the record, name the same earlier row.

func (w productWorld) chunk(t *testing.T, imp uuid.UUID, dryRun bool, taken map[string]string, rows ...command.ImportProductRow) bulkimport.LandingResult {
	t.Helper()
	res, err := w.h.Handle(t.Context(), command.ImportProductsCommand{
		TenantID: w.tid, Actor: w.actor, CommandID: uuid.New(),
		Request: bulkimport.LandingRequest[command.ImportProductRow]{DryRun: dryRun, ImportID: imp, FileName: "nemo.xlsx",
			AssumeTaken: taken, Rows: rows},
	})
	require.NoError(t, err)
	return res
}

func (w batchWorld) chunk(t *testing.T, imp uuid.UUID, dryRun bool, assume map[bulkimport.Kind][]string, taken map[string]string, rows ...command.ImportBatchRow) bulkimport.LandingResult {
	t.Helper()
	res, err := w.h.Handle(t.Context(), command.ImportBatchesCommand{
		TenantID: w.tid, Actor: w.actor, CommandID: uuid.New(),
		Request: bulkimport.LandingRequest[command.ImportBatchRow]{DryRun: dryRun, ImportID: imp, FileName: "nemo.xlsx",
			AssumeKeys: assume, AssumeTaken: taken, Rows: rows},
	})
	require.NoError(t, err)
	return res
}

func TestImportProducts_ALandedProductTakesItsSKU(t *testing.T) {
	t.Parallel()
	for _, dry := range []bool{true, false} {
		w := newProductWorld(t, commercepolicy.DrugScheduleOptional)
		res := w.chunk(t, uuid.New(), dry, nil, productRow("1001", "NEMOCIN", sku("nem500")), productRow("1002", "TWIN", sku("NEM500")))
		require.Equal(t, []string{bulkimport.TakenValue("sku", "NEM500")}, res.Rows[0].Takes, "dry run %v", dry)
		require.Empty(t, res.Rows[1].Takes, "to fix")
	}
}

func TestImportProducts_ASKUAnEarlierChunkTookNamesItsRow(t *testing.T) {
	t.Parallel()
	w := newProductWorld(t, commercepolicy.DrugScheduleOptional)
	imp := uuid.New()
	taken := map[string]string{bulkimport.TakenValue("sku", "NEM500"): "1001"}
	want := &bulkimport.Ref{Kind: bulkimport.KindProducts, SourceKey: "1001"}

	dry := w.chunk(t, imp, true, taken, productRow("1501", "TWIN", sku("nem500")))
	require.Equal(t, []bulkimport.State{"to_fix"}, states(dry))
	require.Equal(t, []bulkimport.Reason{{Code: "clashes_with", Field: "sku", Ref: want}}, dry.Rows[0].Reasons)

	first := w.chunk(t, imp, false, nil, productRow("1001", "NEMOCIN", sku("NEM500")))
	res := w.chunk(t, imp, false, taken, productRow("1501", "TWIN", sku("nem500")))
	require.Equal(t, []bulkimport.Reason{{Code: "clashes_with", Field: "sku", Ref: want, RecordID: first.Rows[0].ID}}, res.Rows[0].Reasons)

	// on a commit the record decides: a SKU no product holds clashes with nothing
	free := w.chunk(t, imp, false, map[string]string{bulkimport.TakenValue("sku", "FREE"): "1009"}, productRow("1502", "FREE", sku("free"), gst("5")))
	require.Equal(t, []bulkimport.State{"created"}, states(free))
}

// A commit names an earlier chunk's row only when the product holding the SKU is the one THIS import landed
// under that row's key: a claim against a product another import landed, or under a key that landed another
// product, names the record alone (owner ruling, lane DR fix round 1).
func TestImportProducts_ACommitNeverTrustsAForgedRow(t *testing.T) {
	t.Parallel()
	w := newProductWorld(t, commercepolicy.DrugScheduleOptional)
	other := w.chunk(t, uuid.New(), false, nil, productRow("1001", "NEMOCIN", sku("NEM500")))
	imp := uuid.New()
	w.chunk(t, imp, false, nil, productRow("1002", "OTHER", sku("OTH1")))
	for _, key := range []string{"1001", "1002", "9999"} {
		res := w.chunk(t, imp, false, map[string]string{bulkimport.TakenValue("sku", "NEM500"): key}, productRow("1501", "TWIN", sku("nem500")))
		require.Equal(t, []bulkimport.Reason{{Code: "clashes_with", Field: "sku", RecordID: other.Rows[0].ID}}, res.Rows[0].Reasons, "claimed %s", key)
	}
}

// A batch takes its number under its product, named by the product's key (a dry run may only assume it).
func TestImportBatches_ABatchNumberAnEarlierChunkTookNamesItsRow(t *testing.T) {
	t.Parallel()
	w := newBatchWorld(t)
	imp := uuid.New()
	value := bulkimport.TakenValue("batch_number", "P7", "NB1")
	assumed := map[bulkimport.Kind][]string{bulkimport.KindProducts: {"P7"}}

	first := w.chunk(t, imp, true, assumed, nil, batchRow("B1", "P7", "NB1"))
	require.Equal(t, []string{value}, first.Rows[0].Takes)

	taken := map[string]string{value: "B1"}
	want := &bulkimport.Ref{Kind: bulkimport.KindBatches, SourceKey: "B1"}
	dry := w.chunk(t, imp, true, assumed, taken, batchRow("B501", "P7", "NB1"), batchRow("B502", "P7", "NB2"))
	require.Equal(t, []bulkimport.State{"to_fix", "incomplete"}, states(dry))
	require.Equal(t, []bulkimport.Reason{{Code: "clashes_with", Field: "batch_number", Ref: want}}, dry.Rows[0].Reasons)

	// the commit: the product landed (key 1001), and an earlier chunk of the import landed B1 under it
	commit := uuid.New()
	landed := w.chunk(t, commit, false, nil, nil, batchRow("B1", "1001", "NB1"))
	require.Equal(t, []string{bulkimport.TakenValue("batch_number", "1001", "NB1")}, landed.Rows[0].Takes)
	claim := map[string]string{bulkimport.TakenValue("batch_number", "1001", "NB1"): "B1"}
	res := w.chunk(t, commit, false, nil, claim, batchRow("B501", "1001", "NB1"))
	require.Equal(t, []bulkimport.Reason{{Code: "clashes_with", Field: "batch_number", Ref: want, RecordID: landed.Rows[0].ID}}, res.Rows[0].Reasons)

	// another import's commit claiming B1 names the batch alone
	forged := w.chunk(t, uuid.New(), false, nil, claim, batchRow("B502", "1001", "NB1"))
	require.Equal(t, []bulkimport.Reason{{Code: "clashes_with", Field: "batch_number", RecordID: landed.Rows[0].ID}}, forged.Rows[0].Reasons)
}
