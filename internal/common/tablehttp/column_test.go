package tablehttp_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
)

func TestCell_FormatsEachKindForJSONAndCSV(t *testing.T) {
	t.Parallel()
	d := time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		cell tablehttp.Cell
		json any
		csv  string
	}{
		"text":            {tablehttp.Text("=1+1"), "=1+1", "=1+1"},
		"money":           {tablehttp.Money(123450), int64(123450), "1234.50"},
		"negative paise":  {tablehttp.Money(-5), int64(-5), "-0.05"},
		"quantity":        {tablehttp.Quantity(-12), int64(-12), "-12"},
		"half rate":       {tablehttp.Rate(250), int64(250), "2.5"},
		"whole rate":      {tablehttp.Rate(1800), int64(1800), "18"},
		"date":            {tablehttp.Date(d), "2026-11-03", "2026-11-03"},
		"no date":         {tablehttp.Date(time.Time{}), nil, ""},
		"yes":             {tablehttp.Flag(true), true, "Yes"},
		"no":              {tablehttp.Flag(false), false, "No"},
		"empty money":     {tablehttp.Empty(tablehttp.KindMoney), nil, ""},
		"zero value cell": {tablehttp.Cell{}, nil, ""},
	} {
		assert.Equal(t, c.json, c.cell.JSON(), name)
		assert.Equal(t, c.csv, c.cell.CSV(), name)
	}
}

type row struct {
	name  string
	paise int64
}

func column(key string, kind tablehttp.Kind, total bool) tablehttp.Column[row] {
	return tablehttp.Column[row]{
		ColumnMeta: tablehttp.ColumnMeta{Key: key, Label: key, Kind: kind, Total: total, Priority: 1},
		Value:      func(r row) tablehttp.Cell { return tablehttp.Money(r.paise) },
	}
}

func TestCheckColumns_RefusesDuplicateKeysTotalsOnTextAndMissingValues(t *testing.T) {
	t.Parallel()
	ok := []tablehttp.Column[row]{column("name", tablehttp.KindText, false), column("taxable_paise", tablehttp.KindMoney, true)}
	require.NoError(t, tablehttp.CheckColumns(ok))

	noValue := column("a", tablehttp.KindText, false)
	noValue.Value = nil
	priority := column("a", tablehttp.KindText, false)
	priority.Priority = 4
	label := column("a", tablehttp.KindText, false)
	label.Label = ""
	for name, cols := range map[string][]tablehttp.Column[row]{
		"no columns":    nil,
		"duplicate key": {column("a", tablehttp.KindText, false), column("a", tablehttp.KindText, false)},
		"not snake":     {column("aB", tablehttp.KindText, false)},
		"the ref key":   {column("ref", tablehttp.KindText, false)},
		"total on text": {column("a", tablehttp.KindText, true)},
		"total on rate": {column("a", tablehttp.KindRate, true)},
		"unknown kind":  {column("a", "amount", false)},
		"no value":      {noValue},
		"priority":      {priority},
		"no label":      {label},
	} {
		assert.Error(t, tablehttp.CheckColumns(cols), name)
	}
}
