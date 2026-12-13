package workbooktest_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/cmd/import-workbook/workbook"
	"github.com/leadkart/leadkart-go/cmd/import-workbook/workbooktest"
)

func read(t *testing.T, seed int64, size workbooktest.Size) *workbook.Book {
	t.Helper()
	b, err := workbook.Read(workbooktest.Write(t, workbooktest.Build(seed, size)))
	require.NoError(t, err)
	return b
}

func rowWarnings(b *workbook.Book) []string {
	var out []string
	for _, s := range b.Sheets {
		for _, r := range s.Rows {
			out = append(out, r.Warnings...)
		}
	}
	return out
}

func TestBuild_IsAValidV1Workbook(t *testing.T) {
	t.Parallel()
	b := read(t, 1, workbooktest.Small)
	require.Empty(t, b.Warnings)
	require.Empty(t, rowWarnings(b))
	require.Equal(t, 1, b.Version)
	require.Equal(t, workbooktest.CutOver, b.CutOver.Format("2006-01-02"))
	counts := map[string]int{}
	for _, s := range b.Sheets {
		require.Empty(t, s.Refused, s.Sheet.Name)
		counts[s.Sheet.Name] = len(s.Rows)
	}
	// Open bills: one bill per customer and per supplier, and the first customer's opening difference.
	require.Equal(t, map[string]int{"Suppliers": 3, "Products": 4, "Batches": 8, "Customers": 3, "Open bills": 7}, counts)
}

func TestBuild_IsSeeded(t *testing.T) {
	t.Parallel()
	a, b := read(t, 7, workbooktest.Small), read(t, 7, workbooktest.Small)
	rows := func(b *workbook.Book) [][]workbook.Row { // a sheet's layout holds funcs, which never compare equal
		var out [][]workbook.Row
		for _, s := range b.Sheets {
			out = append(out, s.Rows)
		}
		return out
	}
	require.Equal(t, rows(a), rows(b))
	c := read(t, 8, workbooktest.Small)
	require.NotEqual(t, rows(a), rows(c))
}

func TestBuild_ProblemsAddEachProblemRow(t *testing.T) {
	t.Parallel()
	size := workbooktest.Small
	size.Problems = true
	b := read(t, 1, size)
	keys := map[string][]string{}
	for _, s := range b.Sheets {
		for _, r := range s.Rows {
			keys[s.Sheet.Name] = append(keys[s.Sheet.Name], r.Members["source_key"])
		}
	}
	for _, p := range workbooktest.ProblemRows() {
		require.Contains(t, keys[p.Sheet], p.SourceKey)
	}
	warnings := rowWarnings(b)
	require.Len(t, warnings, 2)
	require.Contains(t, warnings[0], "leading zero")
	require.Contains(t, warnings[1], "formula")
}

// The customer whose phone repeats the first customer's follows the customers directly: with
// Customers = bulkimport.MaxRows it is the first row of the sheet's second chunk.
func TestBuild_APhoneClashRepeatsTheFirstCustomersMobileAfterTheCustomers(t *testing.T) {
	t.Parallel()
	size := workbooktest.Small
	size.Problems = true
	b := read(t, 1, size)
	for _, s := range b.Sheets {
		if s.Sheet.Name != "Customers" {
			continue
		}
		clash := s.Rows[size.Customers]
		require.Equal(t, workbooktest.KeyCustomerPhoneClash, clash.Members["source_key"])
		require.NotEmpty(t, clash.Members["phone"])
		require.Equal(t, s.Rows[0].Members["phone"], clash.Members["phone"])
		require.NotEqual(t, s.Rows[0].Members["name"], clash.Members["name"])
		return
	}
	t.Fatal("no Customers sheet")
}
