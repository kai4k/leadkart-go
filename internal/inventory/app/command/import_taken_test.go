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

func (w productWorld) chunk(t *testing.T, dryRun bool, assume map[bulkimport.Kind][]string, taken map[string]string, rows ...command.ImportProductRow) bulkimport.LandingResult {
	t.Helper()
	res, err := w.h.Handle(t.Context(), command.ImportProductsCommand{
		TenantID: w.tid, Actor: w.actor, CommandID: uuid.New(),
		Request: bulkimport.LandingRequest[command.ImportProductRow]{DryRun: dryRun, ImportID: uuid.New(), FileName: "nemo.xlsx",
			AssumeKeys: assume, AssumeTaken: taken, Rows: rows},
	})
	require.NoError(t, err)
	return res
}

func (w batchWorld) chunk(t *testing.T, dryRun bool, assume map[bulkimport.Kind][]string, taken map[string]string, rows ...command.ImportBatchRow) bulkimport.LandingResult {
	t.Helper()
	res, err := w.h.Handle(t.Context(), command.ImportBatchesCommand{
		TenantID: w.tid, Actor: w.actor, CommandID: uuid.New(),
		Request: bulkimport.LandingRequest[command.ImportBatchRow]{DryRun: dryRun, ImportID: uuid.New(), FileName: "nemo.xlsx",
			AssumeKeys: assume, AssumeTaken: taken, Rows: rows},
	})
	require.NoError(t, err)
	return res
}

func TestImportProducts_ALandedProductTakesItsSKU(t *testing.T) {
	t.Parallel()
	for _, dry := range []bool{true, false} {
		w := newProductWorld(t, commercepolicy.DrugScheduleOptional)
		res := w.chunk(t, dry, nil, nil, productRow("1001", "NEMOCIN", sku("nem500")), productRow("1002", "TWIN", sku("NEM500")))
		require.Equal(t, []string{bulkimport.TakenValue("sku", "NEM500")}, res.Rows[0].Takes, "dry run %v", dry)
		require.Empty(t, res.Rows[1].Takes, "to fix")
	}
}

func TestImportProducts_ASKUAnEarlierChunkTookNamesItsRow(t *testing.T) {
	t.Parallel()
	w := newProductWorld(t, commercepolicy.DrugScheduleOptional)
	taken := map[string]string{bulkimport.TakenValue("sku", "NEM500"): "1001"}
	want := &bulkimport.Ref{Kind: bulkimport.KindProducts, SourceKey: "1001"}

	dry := w.chunk(t, true, nil, taken, productRow("1501", "TWIN", sku("nem500")))
	require.Equal(t, []bulkimport.State{"to_fix"}, states(dry))
	require.Equal(t, []bulkimport.Reason{{Code: "clashes_with", Field: "sku", Ref: want}}, dry.Rows[0].Reasons)

	first := w.commit(t, productRow("1001", "NEMOCIN", sku("NEM500")))
	res := w.chunk(t, false, nil, taken, productRow("1501", "TWIN", sku("nem500")))
	require.Equal(t, []bulkimport.Reason{{Code: "clashes_with", Field: "sku", Ref: want, RecordID: first.Rows[0].ID}}, res.Rows[0].Reasons)

	// on a commit the record decides: a SKU no product holds clashes with nothing
	free := w.chunk(t, false, nil, map[string]string{bulkimport.TakenValue("sku", "FREE"): "1009"}, productRow("1502", "FREE", sku("free"), gst("5")))
	require.Equal(t, []bulkimport.State{"created"}, states(free))
}

// A batch takes its number under its product, named by the product's key (a dry run may only assume it).
func TestImportBatches_ABatchNumberAnEarlierChunkTookNamesItsRow(t *testing.T) {
	t.Parallel()
	w := newBatchWorld(t)
	value := bulkimport.TakenValue("batch_number", "P7", "NB1")
	assumed := map[bulkimport.Kind][]string{bulkimport.KindProducts: {"P7"}}

	first := w.chunk(t, true, assumed, nil, batchRow("B1", "P7", "NB1"))
	require.Equal(t, []string{value}, first.Rows[0].Takes)

	taken := map[string]string{value: "B1"}
	want := &bulkimport.Ref{Kind: bulkimport.KindBatches, SourceKey: "B1"}
	dry := w.chunk(t, true, assumed, taken, batchRow("B501", "P7", "NB1"), batchRow("B502", "P7", "NB2"))
	require.Equal(t, []bulkimport.State{"to_fix", "incomplete"}, states(dry))
	require.Equal(t, []bulkimport.Reason{{Code: "clashes_with", Field: "batch_number", Ref: want}}, dry.Rows[0].Reasons)

	// the commit: the product landed (key 1001), and an earlier chunk landed B1 under it
	landed := w.commit(t, batchRow("B1", "1001", "NB1"))
	require.Equal(t, []string{bulkimport.TakenValue("batch_number", "1001", "NB1")}, landed.Rows[0].Takes)
	res := w.chunk(t, false, nil, map[string]string{bulkimport.TakenValue("batch_number", "1001", "NB1"): "B1"}, batchRow("B501", "1001", "NB1"))
	require.Equal(t, []bulkimport.Reason{{Code: "clashes_with", Field: "batch_number", Ref: want, RecordID: landed.Rows[0].ID}}, res.Rows[0].Reasons)
}
