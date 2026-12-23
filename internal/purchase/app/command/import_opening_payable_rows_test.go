package command_test

import (
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/stretchr/testify/require"
	"testing"
)

// The unique values earlier chunks of an import took (assume_taken) clash like an earlier row of the chunk:
// the dry run, which landed nothing, and the commit, which finds the record, name the same earlier row.

func (r *payablesRig) chunk(t *testing.T, imp uuid.UUID, dryRun bool, taken map[string]string, rs ...command.ImportOpeningPayableRow) bulkimport.LandingResult {
	t.Helper()
	res, err := r.h.Handle(t.Context(), r.cmd(bulkimport.LandingRequest[command.ImportOpeningPayableRow]{
		DryRun: dryRun, ImportID: imp, FileName: "bills.xlsx", AssumeTaken: taken, Rows: rs}))
	require.NoError(t, err)
	return res
}

func (r *importRig) chunk(t *testing.T, imp uuid.UUID, dryRun bool, taken map[string]string, rs ...command.ImportSupplierRow) bulkimport.LandingResult {
	t.Helper()
	res, err := r.h.Handle(t.Context(), command.ImportSuppliersCommand{TenantID: r.w.tenantID,
		Actor:     bulkimport.Actor{MembershipID: uuid.MustParse(string(r.w.actor))},
		Request:   bulkimport.LandingRequest[command.ImportSupplierRow]{DryRun: dryRun, ImportID: imp, FileName: "suppliers.xlsx", AssumeTaken: taken, Rows: rs},
		CommandID: uuid.New()})
	require.NoError(t, err)
	return res
}

func TestImportOpeningPayables_ABillAnEarlierChunkTookNamesItsRow(t *testing.T) {
	t.Parallel()
	r := newPayablesRig(t)
	imp := uuid.New()
	value := bulkimport.TakenValue("bill_number", "S30", "bill", "INV-B1", "2026-10-01")
	first := r.chunk(t, imp, true, nil, payable("B1", "S30"), payable("D1", "S30", entry("Opening difference"), billNumber("")))
	require.Equal(t, []string{value}, first.Rows[0].Takes)
	require.Equal(t, []string{bulkimport.TakenValue("entry", "S30", "difference")}, first.Rows[1].Takes)

	taken := map[string]string{value: "B1"}
	want := &bulkimport.Ref{Kind: bulkimport.KindOpeningPayables, SourceKey: "B1"}
	later := []command.ImportOpeningPayableRow{payable("B1#2", "S30", billNumber("INV-B1")), payable("B2", "S30")}
	dry := r.chunk(t, imp, true, taken, later...)
	require.Equal(t, []bulkimport.State{"to_fix", "created"}, states(dry))
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "bill_number", Ref: want}}, dry.Rows[0].Reasons)

	landed := r.chunk(t, imp, false, nil, payable("B1", "S30"))
	res := r.chunk(t, imp, false, taken, later...)
	require.Equal(t, states(dry), states(res))
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "bill_number", Ref: want, RecordID: landed.Rows[0].ID}}, res.Rows[0].Reasons)

	// on a commit the record decides: a bill nothing posted clashes with nothing
	free := r.chunk(t, imp, false, map[string]string{bulkimport.TakenValue("bill_number", "S0", "bill", "INV-B9", "2026-10-01"): "B9"},
		payable("B9#2", "S0", billNumber("INV-B9")))
	require.Equal(t, []bulkimport.State{"created"}, states(free))
}

// An active supplier that lands takes its GSTIN; an inactive one takes nothing (only live suppliers hold one).
func TestImportSuppliers_AGSTINAnEarlierChunkTookNamesItsRow(t *testing.T) {
	t.Parallel()
	r := newImportRig(t)
	imp := uuid.New()
	value := bulkimport.TakenValue("gstin", validGSTIN27)
	first := r.chunk(t, imp, true, nil, supplierRow("G1", "First", gstin(validGSTIN27), licences(drugLicence, "")))
	require.Equal(t, []string{value}, first.Rows[0].Takes)
	inactive := r.chunk(t, imp, true, nil, supplierRow("G0", "Gone", gstin(validGSTIN27), licences(drugLicence, ""), status("Inactive")))
	require.Empty(t, inactive.Rows[0].Takes)

	taken := map[string]string{value: "G1"}
	want := &bulkimport.Ref{Kind: bulkimport.KindSuppliers, SourceKey: "G1"}
	later := []command.ImportSupplierRow{supplierRow("G2", "Second", gstin(validGSTIN27), licences(drugLicence, ""))}
	dry := r.chunk(t, imp, true, taken, later...)
	require.Equal(t, []bulkimport.State{"to_fix"}, states(dry))
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "gstin", Ref: want}}, dry.Rows[0].Reasons)

	landed := r.chunk(t, imp, false, nil, supplierRow("G1", "First", gstin(validGSTIN27), licences(drugLicence, "")))
	res := r.chunk(t, imp, false, taken, later...)
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "gstin", Ref: want, RecordID: landed.Rows[0].ID}}, res.Rows[0].Reasons)
}

// A commit names an earlier chunk's row only beside the record THIS import landed under that row's key
// (owner ruling, lane DR fix round 1): a claim against another import's bill or supplier names the record alone.
func TestImportOpeningPayables_ACommitNeverTrustsAForgedRow(t *testing.T) {
	t.Parallel()
	r := newPayablesRig(t)
	landed := r.chunk(t, uuid.New(), false, nil, payable("B1", "S30"))
	res := r.chunk(t, uuid.New(), false, map[string]string{bulkimport.TakenValue("bill_number", "S30", "bill", "INV-B1", "2026-10-01"): "B1"},
		payable("B1#2", "S30", billNumber("INV-B1")))
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "bill_number", RecordID: landed.Rows[0].ID}}, res.Rows[0].Reasons)
}

func TestImportSuppliers_ACommitNeverTrustsAForgedRow(t *testing.T) {
	t.Parallel()
	r := newImportRig(t)
	landed := r.chunk(t, uuid.New(), false, nil, supplierRow("G1", "First", gstin(validGSTIN27), licences(drugLicence, "")))
	res := r.chunk(t, uuid.New(), false, map[string]string{bulkimport.TakenValue("gstin", validGSTIN27): "G1"},
		supplierRow("G2", "Second", gstin(validGSTIN27), licences(drugLicence, "")))
	require.Equal(t, []bulkimport.Reason{{Code: bulkimport.CodeClashesWith, Field: "gstin", RecordID: landed.Rows[0].ID}}, res.Rows[0].Reasons)
}

// anOrigin is the origin of an imported supplier: a fresh import and a key no other supplier carries.
func anOrigin() bulkimport.Origin {
	return bulkimport.Origin{ImportID: uuid.New(), SourceKey: uuid.NewString()}
}
