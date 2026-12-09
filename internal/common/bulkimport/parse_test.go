package bulkimport_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

func TestParseRupees(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]int64{"123456.50": 12345650, "1200": 120000, "-2500": -250000, "0.5": 50, "0.05": 5, "-0.01": -1, "0": 0} {
		got, ok := bulkimport.ParseRupees(in)
		require.True(t, ok, in)
		require.Equal(t, want, got, in)
	}
	for _, bad := range []string{"12.345", "1,200", "1,23,456.50", "₹ 1,200", "₹1200", "abc", "", "-", ".", ".5", "7.", "+5", " 5", "1e3", "--1", "5-", "99999999999999999999"} {
		_, ok := bulkimport.ParseRupees(bad)
		require.False(t, ok, bad)
	}
}

func TestParseWhole(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]int64{"0": 0, "12": 12, "-3": -3, "4.0": 4, "4.00": 4} {
		got, ok := bulkimport.ParseWhole(in)
		require.True(t, ok, in)
		require.Equal(t, want, got)
	}
	for _, bad := range []string{"", "1.5", "1.01", "1.", "1,000", "x", "+1", " 1"} {
		_, ok := bulkimport.ParseWhole(bad)
		require.False(t, ok, bad)
	}
}

func TestParseDate(t *testing.T) {
	t.Parallel()
	got, ok := bulkimport.ParseDate("2026-03-31")
	require.True(t, ok)
	require.Equal(t, time.Date(2026, 3, 31, 0, 0, 0, 0, time.UTC), got)
	for _, bad := range []string{"", "2026-02-30", "31-03-2026", "2026-3-31", "2026-03-31T00:00:00Z"} {
		_, ok := bulkimport.ParseDate(bad)
		require.False(t, ok, bad)
	}
}

func TestParseMonth_IsItsLastDay(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]time.Time{
		"2028-02": time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC),
		"2027-02": time.Date(2027, 2, 28, 0, 0, 0, 0, time.UTC),
		"2027-12": time.Date(2027, 12, 31, 0, 0, 0, 0, time.UTC),
	} {
		got, ok := bulkimport.ParseMonth(in)
		require.True(t, ok, in)
		require.Equal(t, want, got, in)
	}
	for _, bad := range []string{"", "2027-13", "2027-1", "2027-02-01", "02-2027"} {
		_, ok := bulkimport.ParseMonth(bad)
		require.False(t, ok, bad)
	}
}

func TestParseYesNo(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	for in, want := range map[string]*bool{"yes": &yes, "YES": &yes, "No": &no, "no": &no, "": nil} {
		got, ok := bulkimport.ParseYesNo(in)
		require.True(t, ok, in)
		require.Equal(t, want, got, in)
	}
	for _, bad := range []string{"y", "true", "1", "maybe"} {
		_, ok := bulkimport.ParseYesNo(bad)
		require.False(t, ok, bad)
	}
}
