package workbook_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/xuri/excelize/v2"

	"github.com/leadkart/leadkart-go/cmd/import-workbook/workbook"
	"github.com/leadkart/leadkart-go/cmd/import-workbook/workbooktest"
)

// synthetic is a small synthetic workbook, changed by edit before it is written.
func synthetic(t *testing.T, edit func(f *excelize.File)) string {
	t.Helper()
	f := workbooktest.Build(1, workbooktest.Small)
	if edit != nil {
		edit(f)
	}
	return workbooktest.Write(t, f)
}

func sheetOf(t *testing.T, b *workbook.Book, name string) workbook.SheetData {
	t.Helper()
	for _, s := range b.Sheets {
		if s.Sheet.Name == name {
			return s
		}
	}
	t.Fatalf("no sheet %q read", name)
	return workbook.SheetData{}
}

func v1Sheet(name string) workbook.Sheet {
	for _, s := range workbook.V1() {
		if s.Name == name {
			return s
		}
	}
	panic(name)
}

func colLetter(t *testing.T, sheet, column string) string {
	t.Helper()
	ref := workbooktest.CellOf(v1Sheet(sheet), column, 1)
	return strings.TrimSuffix(ref, "1")
}

func TestRead_RefusesAnotherVersion(t *testing.T) {
	t.Parallel()
	_, err := workbook.Read(synthetic(t, func(f *excelize.File) {
		require.NoError(t, f.SetCellValue(workbook.ReadMeSheet, "B1", 2))
	}))
	require.ErrorIs(t, err, workbook.ErrVersion)
	require.EqualError(t, err, "workbook version 2: this importer reads version 1")
}

func TestRead_RefusesAWorkbookWithoutItsVersion(t *testing.T) {
	t.Parallel()
	_, err := workbook.Read(synthetic(t, func(f *excelize.File) {
		require.NoError(t, f.SetCellValue(workbook.ReadMeSheet, "A1", "Version"))
	}))
	require.ErrorIs(t, err, workbook.ErrVersion)
}

func TestRead_RefusesAWorkbookWithoutReadMe(t *testing.T) {
	t.Parallel()
	_, err := workbook.Read(synthetic(t, func(f *excelize.File) {
		require.NoError(t, f.SetSheetName(workbook.ReadMeSheet, "About"))
	}))
	require.ErrorIs(t, err, workbook.ErrNoReadMe)
}

func TestRead_RefusesAnythingButXLSX(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	csv := filepath.Join(dir, "book.csv")
	require.NoError(t, os.WriteFile(csv, []byte("Source key,Name\n"), 0o600))
	_, err := workbook.Read(csv)
	require.ErrorIs(t, err, workbook.ErrNotXLSX)

	notZip := filepath.Join(dir, "book.xlsx")
	require.NoError(t, os.WriteFile(notZip, []byte("Source key,Name\n"), 0o600))
	_, err = workbook.Read(notZip)
	require.ErrorIs(t, err, workbook.ErrNotXLSX)
}

func TestRead_TheReadMeLabels(t *testing.T) {
	t.Parallel()
	b, err := workbook.Read(synthetic(t, nil))
	require.NoError(t, err)
	require.Equal(t, 1, b.Version)
	require.Equal(t, "Synthetic", b.Source)
	require.Equal(t, "2025-26", b.Year)
	require.Equal(t, "2026-04-01", b.CutOver.Format("2006-01-02"))
}

func TestRead_SheetsInLinkOrder(t *testing.T) {
	t.Parallel()
	b, err := workbook.Read(synthetic(t, nil))
	require.NoError(t, err)
	var kinds []string
	for _, s := range b.Sheets {
		kinds = append(kinds, s.Sheet.Key)
	}
	require.Equal(t, []string{"suppliers", "products", "batches", "customers", "opening_bills"}, kinds)
}

func TestRead_RefusesOnlyTheSheetWithoutItsNameColumn(t *testing.T) {
	t.Parallel()
	b, err := workbook.Read(synthetic(t, func(f *excelize.File) {
		require.NoError(t, f.RemoveCol("Products", colLetter(t, "Products", "Name")))
	}))
	require.NoError(t, err)
	products := sheetOf(t, b, "Products")
	require.Contains(t, products.Refused, `"Name"`)
	suppliers := sheetOf(t, b, "Suppliers")
	require.Empty(t, suppliers.Refused)
	require.Len(t, suppliers.Rows, 3)
}

func TestRead_RefusesASheetWithoutItsSourceKeyColumn(t *testing.T) {
	t.Parallel()
	b, err := workbook.Read(synthetic(t, func(f *excelize.File) {
		require.NoError(t, f.RemoveCol("Customers", "A"))
	}))
	require.NoError(t, err)
	require.Contains(t, sheetOf(t, b, "Customers").Refused, `"Source key"`)
}

// The carry from Task 1: an opening difference has no bill number, so Open bills without the column
// is read, and its rows go to Go.
func TestRead_OpenBillsWithoutABillNumberColumnIsRead(t *testing.T) {
	t.Parallel()
	b, err := workbook.Read(synthetic(t, func(f *excelize.File) {
		require.NoError(t, f.RemoveCol("Open bills", colLetter(t, "Open bills", "Bill number")))
	}))
	require.NoError(t, err)
	bills := sheetOf(t, b, "Open bills")
	require.Empty(t, bills.Refused)
	require.Len(t, bills.Rows, 7)
	last := bills.Rows[len(bills.Rows)-1]
	require.Equal(t, "Opening difference", last.Members["entry"])
	require.NotContains(t, last.Members, "bill_number")
}

func TestRead_UnknownColumnsAndSheetsWarn(t *testing.T) {
	t.Parallel()
	b, err := workbook.Read(synthetic(t, func(f *excelize.File) {
		_, err := f.NewSheet("Manufacturers")
		require.NoError(t, err)
		extra, err := excelize.CoordinatesToCellName(len(v1Sheet("Batches").Columns)+1, 1)
		require.NoError(t, err)
		require.NoError(t, f.SetCellValue("Batches", extra, "Stock in MARG"))
		require.NoError(t, f.SetCellValue("Batches", strings.TrimSuffix(extra, "1")+"2", 99))
	}))
	require.NoError(t, err)
	require.Len(t, b.Warnings, 2)
	require.Contains(t, b.Warnings[0], `"Manufacturers"`)
	require.Contains(t, b.Warnings[1], `"Stock in MARG"`)
	batch := sheetOf(t, b, "Batches").Rows[0]
	require.Equal(t, "99", batch.Cells["Stock in MARG"])
	require.NotContains(t, batch.Members, "Stock in MARG")
	require.Empty(t, batch.Warnings)
}

func TestRead_FormulaWithoutValueIsEmptyAndWarned(t *testing.T) {
	t.Parallel()
	cell := workbooktest.CellOf(v1Sheet("Batches"), "Opening stock", 2)
	b, err := workbook.Read(synthetic(t, func(f *excelize.File) {
		require.NoError(t, f.SetCellValue("Batches", cell, nil)) // a formula written without its value, as openpyxl does
		require.NoError(t, f.SetCellFormula("Batches", cell, "=F2+G2"))
	}))
	require.NoError(t, err)
	row := sheetOf(t, b, "Batches").Rows[0]
	require.Empty(t, row.Members["opening_stock"])
	require.Len(t, row.Warnings, 1)
	require.Contains(t, row.Warnings[0], "Batches!"+cell)
}

func TestRead_RowsCarryTheirNumberMembersAndCells(t *testing.T) {
	t.Parallel()
	b, err := workbook.Read(synthetic(t, nil))
	require.NoError(t, err)
	products := sheetOf(t, b, "Products")
	require.Equal(t, 2, products.Rows[0].Number)
	require.Equal(t, 3, products.Rows[1].Number)
	first := products.Rows[0]
	require.Equal(t, "P0001", first.Members["source_key"])
	require.Equal(t, "30049099", first.Members["hsn_code"])
	require.NotContains(t, first.Members, "") // information columns carry no member
	require.Equal(t, "P0001", first.Cells["Source key"])
	require.Equal(t, v1Sheet("Products").Columns[0].Name, products.Headers[0])
	// An Excel number in a money column is digits; Yes/No is lowercased.
	require.NotContains(t, first.Members["default_sale_rate"], "E")
	require.Contains(t, []string{"yes", "no"}, first.Members["own_brand"])
	// Opening stock is an Excel number: a whole number has no decimals.
	stock := sheetOf(t, b, "Batches").Rows[0].Members["opening_stock"]
	require.NotContains(t, stock, ".")
}

func TestRead_SkipsEmptyRowsAndTrimsText(t *testing.T) {
	t.Parallel()
	b, err := workbook.Read(synthetic(t, func(f *excelize.File) {
		require.NoError(t, f.SetCellValue("Suppliers", "A10", "  S0010  "))
		require.NoError(t, f.SetCellValue("Suppliers", "B10", " Late Supplier "))
		require.NoError(t, f.SetCellValue("Suppliers", "S12", "a note on an otherwise empty row"))
	}))
	require.NoError(t, err)
	rows := sheetOf(t, b, "Suppliers").Rows
	require.Len(t, rows, 4)
	require.Equal(t, 10, rows[3].Number)
	require.Equal(t, "S0010", rows[3].Members["source_key"])
	require.Equal(t, "Late Supplier", rows[3].Members["name"])
}

func TestRead_ErrorCellsReadAsEmptyAndWarned(t *testing.T) {
	t.Parallel()
	path := synthetic(t, nil)
	name := workbooktest.CellOf(v1Sheet("Products"), "Name", 2)
	workbooktest.SetRawCell(t, path, "Products", name, "e", "#N/A")
	b, err := workbook.Read(path)
	require.NoError(t, err)
	row := sheetOf(t, b, "Products").Rows[0]
	require.NotContains(t, row.Members, "name")
	require.Len(t, row.Warnings, 1)
	require.Contains(t, row.Warnings[0], "Products!"+name)
	require.Contains(t, row.Warnings[0], "#N/A")
}

func TestRead_RowOfOnlyUnreadableCellsIsKept(t *testing.T) {
	t.Parallel()
	name := workbooktest.CellOf(v1Sheet("Suppliers"), "Name", 10)
	path := synthetic(t, func(f *excelize.File) {
		require.NoError(t, f.SetCellValue("Suppliers", name, "to be replaced"))
	})
	workbooktest.SetRawCell(t, path, "Suppliers", name, "e", "#N/A")
	b, err := workbook.Read(path)
	require.NoError(t, err)
	rows := sheetOf(t, b, "Suppliers").Rows
	require.Len(t, rows, 4)
	require.Equal(t, 10, rows[3].Number)
	require.Empty(t, rows[3].Members)
	require.Len(t, rows[3].Warnings, 1)
}

func TestRead_RowOfOnlyUncachedFormulasIsKept(t *testing.T) {
	t.Parallel()
	name := workbooktest.CellOf(v1Sheet("Suppliers"), "Name", 10)
	b, err := workbook.Read(synthetic(t, func(f *excelize.File) {
		require.NoError(t, f.SetCellFormula("Suppliers", name, "A9"))
	}))
	require.NoError(t, err)
	rows := sheetOf(t, b, "Suppliers").Rows
	require.Len(t, rows, 4)
	require.Len(t, rows[3].Warnings, 1)
}

func TestRead_PrefilledFormulaWithAnEmptyResultIsNoRow(t *testing.T) {
	t.Parallel()
	name := workbooktest.CellOf(v1Sheet("Suppliers"), "Name", 10)
	path := synthetic(t, func(f *excelize.File) {
		require.NoError(t, f.SetCellValue("Suppliers", name, "to be replaced"))
	})
	f, err := excelize.OpenFile(path)
	require.NoError(t, err)
	require.NoError(t, f.SetCellValue("Suppliers", name, nil))
	require.NoError(t, f.SetCellFormula("Suppliers", name, `IF(A10="","",A10)`)) // computed text, here empty
	require.NoError(t, f.Save())
	require.NoError(t, f.Close())
	b, err := workbook.Read(path)
	require.NoError(t, err)
	require.Len(t, sheetOf(t, b, "Suppliers").Rows, 3)
}

func TestRead_PercentCellsScaleBy100(t *testing.T) {
	t.Parallel()
	cell := workbooktest.CellOf(v1Sheet("Products"), "GST %", 2)
	b, err := workbook.Read(synthetic(t, func(f *excelize.File) {
		require.NoError(t, f.SetCellValue("Products", cell, 0.12))
		style, err := f.NewStyle(&excelize.Style{NumFmt: 9}) // 0%
		require.NoError(t, err)
		require.NoError(t, f.SetCellStyle("Products", cell, cell, style))
	}))
	require.NoError(t, err)
	require.Equal(t, "12", sheetOf(t, b, "Products").Rows[0].Members["gst_percent"])
}

func TestRead_BooleanCells(t *testing.T) {
	t.Parallel()
	own := workbooktest.CellOf(v1Sheet("Products"), "Own brand", 2)
	category := workbooktest.CellOf(v1Sheet("Products"), "Category", 2)
	b, err := workbook.Read(synthetic(t, func(f *excelize.File) {
		require.NoError(t, f.SetCellBool("Products", own, true))
		require.NoError(t, f.SetCellBool("Products", category, false))
	}))
	require.NoError(t, err)
	row := sheetOf(t, b, "Products").Rows[0]
	require.Equal(t, "yes", row.Members["own_brand"])
	require.Equal(t, "FALSE", row.Members["category"])
}

func TestRead_ISODateCellsReadAsDates(t *testing.T) {
	t.Parallel()
	path := synthetic(t, nil)
	mfg := workbooktest.CellOf(v1Sheet("Batches"), "Mfg date", 2)
	expiry := workbooktest.CellOf(v1Sheet("Batches"), "Expiry (YYYY-MM)", 2)
	workbooktest.SetRawCell(t, path, "Batches", mfg, "d", "2026-01-08T00:00:00Z")
	workbooktest.SetRawCell(t, path, "Batches", expiry, "d", "2027-03-31T00:00:00")
	b, err := workbook.Read(path)
	require.NoError(t, err)
	row := sheetOf(t, b, "Batches").Rows[0]
	require.Equal(t, "2026-01-08", row.Members["manufacture_date"])
	require.Equal(t, "2027-03", row.Members["expiry"])
}

// A workbook saved in the 1904 date system (old Mac Excel) counts days from 1904-01-01.
func TestRead_The1904DateSystem(t *testing.T) {
	t.Parallel()
	cell := workbooktest.CellOf(v1Sheet("Batches"), "Mfg date", 2)
	b, err := workbook.Read(synthetic(t, func(f *excelize.File) {
		on := true
		require.NoError(t, f.SetWorkbookProps(&excelize.WorkbookPropsOptions{Date1904: &on}))
		require.NoError(t, f.SetCellValue("Batches", cell, 44568)) // 46030 in the 1900 system
		style, err := f.NewStyle(&excelize.Style{NumFmt: 14})
		require.NoError(t, err)
		require.NoError(t, f.SetCellStyle("Batches", cell, cell, style))
		require.NoError(t, f.SetCellValue(workbook.ReadMeSheet, "B4", 44297)) // the cut-over, 2025-04-12 in 1904
	}))
	require.NoError(t, err)
	require.Equal(t, "2026-01-08", sheetOf(t, b, "Batches").Rows[0].Members["manufacture_date"])
	require.Equal(t, "2025-04-12", b.CutOver.Format("2006-01-02"))
}

func TestRead_ADuplicateColumnRefusesTheSheet(t *testing.T) {
	t.Parallel()
	b, err := workbook.Read(synthetic(t, func(f *excelize.File) {
		extra, err := excelize.CoordinatesToCellName(len(v1Sheet("Customers").Columns)+1, 1)
		require.NoError(t, err)
		require.NoError(t, f.SetCellValue("Customers", extra, "Mobile"))
	}))
	require.NoError(t, err)
	require.Equal(t, `the column "Mobile" appears twice`, sheetOf(t, b, "Customers").Refused)
	require.Empty(t, sheetOf(t, b, "Suppliers").Refused)
}

func TestRead_MergedCellsWarn(t *testing.T) {
	t.Parallel()
	b, err := workbook.Read(synthetic(t, func(f *excelize.File) {
		require.NoError(t, f.MergeCell("Products", "D2", "D4"))
	}))
	require.NoError(t, err)
	require.Len(t, b.Warnings, 1)
	require.Contains(t, b.Warnings[0], "Products: cells D2:D4 are merged")
	require.Contains(t, b.Warnings[0], "only D2 holds the value")
}

// Lane OW: Owner mobile and Owner email joined v1 as optional columns, so a v1 workbook written before
// them (neither column) is read whole, with no warning, and its rows carry no owner; one that names
// owners carries them under their members.
func TestRead_TheOwnerColumnsAreOptional(t *testing.T) {
	t.Parallel()
	b, err := workbook.Read(synthetic(t, func(f *excelize.File) {
		email := colLetter(t, "Customers", "Owner email")
		require.NoError(t, f.RemoveCol("Customers", email))
		require.NoError(t, f.RemoveCol("Customers", colLetter(t, "Customers", "Owner mobile")))
	}))
	require.NoError(t, err)
	customers := sheetOf(t, b, "Customers")
	require.Empty(t, customers.Refused)
	require.Empty(t, b.Warnings)
	require.Len(t, customers.Rows, workbooktest.Small.Customers)
	require.NotContains(t, customers.Headers, "Owner mobile")
	for _, r := range customers.Rows {
		require.Empty(t, r.Members["owner_mobile"]+r.Members["owner_email"])
	}

	size := workbooktest.Small
	size.Owners = workbooktest.Owners{Mobile: "9829012345", Email: "owner@example.com"}
	path := workbooktest.Write(t, workbooktest.Build(1, size))
	b, err = workbook.Read(path)
	require.NoError(t, err)
	for _, r := range sheetOf(t, b, "Customers").Rows {
		require.Equal(t, "9829012345", r.Members["owner_mobile"])
		require.Equal(t, "owner@example.com", r.Members["owner_email"])
	}
}
