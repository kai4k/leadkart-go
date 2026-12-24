package tablehttp

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/xuri/excelize/v2"
)

// BookSheet is one sheet of a book, its rows already read.
type BookSheet struct {
	Name    string
	Columns []ColumnMeta
	Rows    [][]Cell
	Totals  bool
}

// BookLoader reads the sheets of a book, no more than limit rows in all.
type BookLoader func(ctx context.Context, limit int) ([]BookSheet, error)

// WriteBook writes the sheets load reads as one XLSX file of at most [MaxXLSXRows] rows.
func (ex *Exporter) WriteBook(ctx context.Context, w io.Writer, load BookLoader) (int, error) {
	loaded, err := load(ctx, MaxXLSXRows+1)
	if err != nil {
		return 0, fmt.Errorf("tablehttp: load book: %w", err)
	}
	total := 0
	for _, s := range loaded {
		total += len(s.Rows)
	}
	if total > MaxXLSXRows {
		return 0, errOverCap
	}
	sheets := make([]sheet, len(loaded))
	for i, s := range loaded {
		sheets[i] = sheet{name: s.Name, columns: s.Columns, totals: s.Totals, rows: func(add func([]Cell) error) error {
			for _, row := range s.Rows {
				if err := add(row); err != nil {
					return err
				}
			}
			return nil
		}}
	}
	if err := writeBook(w, sheets); err != nil {
		return 0, err
	}
	return total, nil
}

// sheet is one sheet to write: rows hands each row to add.
type sheet struct {
	name    string
	columns []ColumnMeta
	totals  bool
	rows    func(add func([]Cell) error) error
}

const (
	totalLabel  = "Total"
	columnWidth = 18
)

// bookStyles are the style ids of a workbook by kind, plain and bold.
type bookStyles struct{ plain, bold map[Kind]int }

func newBookStyles(f *excelize.File) (bookStyles, error) {
	money, date := "#,##0.00", "dd-mm-yyyy"
	formats := map[Kind]*string{
		KindText: nil, KindDate: &date, KindMoney: &money, KindQuantity: nil, KindRate: nil, KindFlag: nil,
	}
	s := bookStyles{plain: map[Kind]int{}, bold: map[Kind]int{}}
	var errs []error
	for kind, format := range formats {
		plain, err := f.NewStyle(&excelize.Style{CustomNumFmt: format})
		errs = append(errs, err)
		bold, err := f.NewStyle(&excelize.Style{CustomNumFmt: format, Font: &excelize.Font{Bold: true}})
		errs = append(errs, err)
		s.plain[kind], s.bold[kind] = plain, bold
	}
	return s, errors.Join(errs...)
}

// writeBook writes the workbook. Every text is a string cell, never a formula.
func writeBook(w io.Writer, sheets []sheet) (err error) {
	f := excelize.NewFile()
	defer func() { err = errors.Join(err, f.Close()) }()
	styles, err := newBookStyles(f)
	if err != nil {
		return fmt.Errorf("tablehttp: workbook styles: %w", err)
	}
	for i, s := range sheets {
		if i == 0 {
			err = f.SetSheetName(f.GetSheetName(0), s.name)
		} else {
			_, err = f.NewSheet(s.name)
		}
		if err == nil {
			err = writeSheet(f, styles, s)
		}
		if err != nil {
			return fmt.Errorf("tablehttp: sheet %q: %w", s.name, err)
		}
	}
	if err := f.Write(w); err != nil {
		return fmt.Errorf("tablehttp: write workbook: %w", err)
	}
	return nil
}

func writeSheet(f *excelize.File, styles bookStyles, s sheet) error {
	out, err := f.NewStreamWriter(s.name)
	if err != nil {
		return err
	}
	// widths and panes go before the first row
	if err := out.SetColWidth(1, len(s.columns), columnWidth); err != nil {
		return err
	}
	if err := out.SetPanes(&excelize.Panes{Freeze: true, YSplit: 1, TopLeftCell: "A2", ActivePane: "bottomLeft"}); err != nil {
		return err
	}
	line := 0
	put := func(values []any) error {
		line++
		ref, err := excelize.CoordinatesToCellName(1, line)
		if err != nil {
			return err
		}
		return out.SetRow(ref, values)
	}
	header := make([]any, len(s.columns))
	for i, c := range s.columns {
		header[i] = excelize.Cell{StyleID: styles.bold[KindText], Value: c.Label}
	}
	if err := put(header); err != nil {
		return err
	}
	sums := make([]int64, len(s.columns))
	err = s.rows(func(cells []Cell) error {
		values := make([]any, len(cells))
		for i, c := range cells {
			values[i] = excelize.Cell{StyleID: styles.plain[c.kind], Value: c.typed()}
			if c.set && s.columns[i].Total {
				sums[i] += c.n
			}
		}
		return put(values)
	})
	if err != nil {
		return err
	}
	if s.totals {
		values := make([]any, len(s.columns))
		for i, c := range s.columns {
			switch {
			case c.Total:
				sum := Cell{kind: c.Kind, n: sums[i], set: true}
				values[i] = excelize.Cell{StyleID: styles.bold[c.Kind], Value: sum.typed()}
			case i == 0:
				values[i] = excelize.Cell{StyleID: styles.bold[KindText], Value: totalLabel}
			}
		}
		if err := put(values); err != nil {
			return err
		}
	}
	return out.Flush()
}

// typed is the cell's value in a workbook: a number, a date, a text or nil.
func (c Cell) typed() any {
	switch {
	case !c.set:
		return nil
	case c.kind == KindMoney || c.kind == KindRate:
		return float64(c.n) / 100
	case c.kind == KindQuantity:
		return c.n
	case c.kind == KindDate:
		return c.date
	}
	return c.CSV()
}
