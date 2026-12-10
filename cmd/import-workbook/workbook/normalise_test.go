package workbook_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/cmd/import-workbook/workbook"
)

// col is the v1 column named name, on whichever sheet has it first.
func col(name string) workbook.Column {
	for _, s := range workbook.V1() {
		if c, ok := s.Column(name); ok {
			return c
		}
	}
	panic("no v1 column " + name)
}

func TestNormalise_ExcelNumbersBecomeText(t *testing.T) {
	t.Parallel()
	v, w := workbook.Normalise(col("Mobile"), "9876543210", true, "")
	require.Equal(t, "9876543210", v)
	require.Empty(t, w)
	v, _ = workbook.Normalise(col("Mobile"), "9.87654321E9", true, "General")
	require.Equal(t, "9876543210", v)
	v, _ = workbook.Normalise(col("PIN"), "110001", true, "0.0")
	require.Equal(t, "110001", v)
	v, w = workbook.Normalise(col("HSN"), "401", true, "")
	require.Equal(t, "401", v)
	require.Contains(t, w, "leading zero")
}

// HSN typed as text keeps its leading zero, and nothing warns.
func TestNormalise_TextIsKeptAsTyped(t *testing.T) {
	t.Parallel()
	v, w := workbook.Normalise(col("HSN"), " 0401 ", false, "@")
	require.Equal(t, "0401", v)
	require.Empty(t, w)
}

func TestNormalise_Money(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{"1,23,456.50": "123456.50", "₹ 1,200": "1200", "₹1,200.75": "1200.75", "-2500": "-2500", "12.345": "12.345"} {
		v, w := workbook.Normalise(col("MRP (₹)"), raw, false, "")
		require.Equal(t, want, v, raw)
		require.Empty(t, w)
	}
	v, _ := workbook.Normalise(col("MRP (₹)"), "52.5", true, "#,##0.00")
	require.Equal(t, "52.5", v)
	v, _ = workbook.Normalise(col("Open amount (₹)"), "-2500", true, "")
	require.Equal(t, "-2500", v)
}

func TestNormalise_ExcelDates(t *testing.T) {
	t.Parallel()
	// Excel day 46030 is 2026-01-08 (day 1 is 1900-01-01, with Excel's 1900 leap day).
	v, _ := workbook.Normalise(col("Mfg date"), "46030", true, "mm-dd-yy")
	require.Equal(t, "2026-01-08", v)
	v, _ = workbook.Normalise(col("Bill date"), "46030", true, `[$-409]d\-mmm\-yyyy;@`)
	require.Equal(t, "2026-01-08", v)
	v, _ = workbook.Normalise(col("Expiry (YYYY-MM)"), "46030", true, "mmm-yy")
	require.Equal(t, "2026-01", v)
	v, _ = workbook.Normalise(col("Expiry (YYYY-MM)"), "2027-03", false, "")
	require.Equal(t, "2027-03", v)
	v, _ = workbook.Normalise(col("Bill date"), "2026-03-10", false, "")
	require.Equal(t, "2026-03-10", v)
	// A number without a date format stays a number: Go judges it.
	v, _ = workbook.Normalise(col("Opening stock"), "46030", true, "General")
	require.Equal(t, "46030", v)
}

func TestNormalise_YesNoIsLowercased(t *testing.T) {
	t.Parallel()
	v, _ := workbook.Normalise(col("Own brand"), "YES", false, "")
	require.Equal(t, "yes", v)
	v, _ = workbook.Normalise(col("Own brand"), "No ", false, "")
	require.Equal(t, "no", v)
}

// Go judges every value: the importer passes anything it does not undo as it is.
func TestNormalise_LeavesEverythingElseToGo(t *testing.T) {
	t.Parallel()
	v, _ := workbook.Normalise(col("Opening stock"), "2.5", true, "")
	require.Equal(t, "2.5", v)
	v, _ = workbook.Normalise(col("Kind"), "manufacturer", false, "")
	require.Equal(t, "manufacturer", v)
	v, _ = workbook.Normalise(col("MRP (₹)"), "about fifty", false, "")
	require.Equal(t, "about fifty", v)
	v, w := workbook.Normalise(col("Name"), "   ", false, "")
	require.Empty(t, v)
	require.Empty(t, w)
}
