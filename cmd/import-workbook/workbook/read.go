package workbook

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/xuri/excelize/v2"
)

// The refusals of a whole workbook. A sheet's own problem refuses only that sheet ([SheetData.Refused]).
var (
	// ErrNotXLSX is a file that is not an .xlsx workbook.
	ErrNotXLSX = errors.New("not an .xlsx workbook")
	// ErrVersion is a workbook of another version, or one that names none.
	ErrVersion = errors.New("this importer reads version 1")
	// ErrNoReadMe is a workbook without the Read me sheet.
	ErrNoReadMe = errors.New(`the workbook has no "Read me" sheet`)
)

// Book is a v1 workbook as the importer reads it.
type Book struct {
	Version      int
	Source, Year string
	// CutOver is the date opening stock and open bills are as of; zero when the Read me names none.
	CutOver time.Time
	// Sheets are the v1 sheets the workbook has, in link order.
	Sheets []SheetData
	// Warnings are the workbook's own: unknown sheets and columns, a cut-over date that does not
	// read. A cell's warnings are on its row.
	Warnings []string
}

// SheetData is one sheet as read.
type SheetData struct {
	Sheet Sheet
	// Headers are the sheet's header texts in file order, unknown columns included.
	Headers []string
	Rows    []Row
	// Refused is why the sheet is refused (a required column missing); "" when it is read.
	Refused string
}

// Row is one non-empty row of a sheet.
type Row struct {
	// Number is the row's number in the sheet (the header is row 1).
	Number int
	// Cells are every column's value by header: what the importer read (and sends, for a member).
	Cells map[string]string
	// Members is the JSON row: the non-empty member values, all strings.
	Members map[string]string
	// Warnings name the row's cells the importer could not read as they were meant ("Batches!H2: ...").
	Warnings []string
}

// Read opens the workbook at path and reads every v1 sheet it has.
func Read(path string) (*Book, error) {
	if !strings.EqualFold(filepath.Ext(path), ".xlsx") {
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), ErrNotXLSX)
	}
	f, err := excelize.OpenFile(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w (%w)", filepath.Base(path), ErrNotXLSX, err)
	}
	defer func() { _ = f.Close() }()
	return read(f)
}

func read(f *excelize.File) (*Book, error) {
	b := &Book{}
	props, err := f.GetWorkbookProps()
	if err != nil {
		return nil, fmt.Errorf("read the workbook's properties: %w", err)
	}
	date1904 := props.Date1904 != nil && *props.Date1904
	if err := readMe(f, b, date1904); err != nil {
		return nil, err
	}
	present := map[string]bool{}
	for _, name := range f.GetSheetList() {
		present[name] = true
		if _, ok := v1Sheet(name); !ok && name != ReadMeSheet {
			b.Warnings = append(b.Warnings, fmt.Sprintf("sheet %q is not a v1 sheet: ignored", name))
		}
	}
	r := &reader{f: f, numFmts: map[int]string{}, date1904: date1904}
	for _, s := range V1() {
		if !present[s.Name] {
			continue
		}
		sd, warnings, err := r.sheet(s)
		if err != nil {
			return nil, err
		}
		b.Sheets = append(b.Sheets, sd)
		b.Warnings = append(b.Warnings, warnings...)
	}
	return b, nil
}

func v1Sheet(name string) (Sheet, bool) {
	for _, s := range V1() {
		if s.Name == name {
			return s, true
		}
	}
	return Sheet{}, false
}

// readMe reads the Read me labels into b: the version must be 1.
func readMe(f *excelize.File, b *Book, date1904 bool) error {
	if idx, err := f.GetSheetIndex(ReadMeSheet); err != nil || idx < 0 {
		return ErrNoReadMe
	}
	rows, err := f.GetRows(ReadMeSheet, excelize.Options{RawCellValue: true})
	if err != nil {
		return fmt.Errorf("read %q: %w", ReadMeSheet, err)
	}
	labels := map[string]string{}
	for _, r := range rows {
		if len(r) >= 2 {
			labels[strings.TrimSpace(r[0])] = strings.TrimSpace(r[1])
		}
	}
	v, ok := labels[VersionLabel]
	if !ok || v == "" {
		return fmt.Errorf("the Read me names no workbook version: %w", ErrVersion)
	}
	if n, err := strconv.ParseFloat(v, 64); err != nil || n != Version {
		return fmt.Errorf("workbook version %s: %w", v, ErrVersion)
	}
	b.Version, b.Source, b.Year = Version, labels[SourceLabel], labels[YearLabel]
	if c := labels[CutOverLabel]; c != "" {
		b.CutOver = cutOver(c, date1904)
		if b.CutOver.IsZero() {
			b.Warnings = append(b.Warnings, fmt.Sprintf("the cut-over date %q is not a date (YYYY-MM-DD)", c))
		}
	}
	return nil
}

// cutOver reads the cut-over date: YYYY-MM-DD text or an Excel date; zero when it is neither.
func cutOver(s string, date1904 bool) time.Time {
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		return t
	}
	if n, err := strconv.ParseFloat(s, 64); err == nil {
		if t, err := excelize.ExcelDateToTime(n, date1904); err == nil {
			return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
		}
	}
	return time.Time{}
}

// reader reads sheets of one file, keeping the number formats it has looked up by style.
type reader struct {
	f        *excelize.File
	numFmts  map[int]string
	date1904 bool
}

// sheet reads s: its header row, then every row with a member value or a warning on a member cell.
func (r *reader) sheet(s Sheet) (SheetData, []string, error) {
	rows, err := r.f.GetRows(s.Name, excelize.Options{RawCellValue: true})
	if err != nil {
		return SheetData{}, nil, fmt.Errorf("read %q: %w", s.Name, err)
	}
	sd := SheetData{Sheet: s}
	if len(rows) == 0 {
		rows = [][]string{{}}
	}
	cols, warnings := r.headers(s, rows[0], &sd)
	merged, err := r.f.GetMergeCells(s.Name, true)
	if err != nil {
		return SheetData{}, nil, fmt.Errorf("read %q: %w", s.Name, err)
	}
	for _, m := range merged {
		warnings = append(warnings, fmt.Sprintf("%s: cells %s:%s are merged: only %s holds the value, the others read as empty",
			s.Name, m.GetStartAxis(), m.GetEndAxis(), m.GetStartAxis()))
	}
	for i, cells := range rows[1:] {
		if row, ok, err := r.row(s, cols, cells, i+2); err != nil {
			return SheetData{}, nil, err
		} else if ok {
			sd.Rows = append(sd.Rows, row)
		}
	}
	return sd, warnings, nil
}

// header is one column of the file: its header text and the v1 column, when it is one.
type header struct {
	name  string
	col   Column
	known bool
}

// headers reads the header row into sd (its headers, and why it is refused) and answers each
// column's header, with a warning per unknown column.
func (r *reader) headers(s Sheet, row []string, sd *SheetData) ([]header, []string) {
	var warnings, refusals []string
	seen := map[string]bool{}
	cols := make([]header, len(row))
	for i, h := range row {
		name := strings.TrimSpace(h)
		if name == "" {
			continue
		}
		if seen[name] {
			if _, known := s.Column(name); known {
				refusals = append(refusals, fmt.Sprintf("the column %q appears twice", name))
			} else {
				warnings = append(warnings, fmt.Sprintf("%s: column %q appears twice: ignored", s.Name, name))
			}
			continue
		}
		seen[name] = true
		sd.Headers = append(sd.Headers, name)
		c, ok := s.Column(name)
		cols[i] = header{name: name, col: c, known: ok}
		if !ok {
			warnings = append(warnings, fmt.Sprintf("%s: column %q is not a v1 column: ignored", s.Name, name))
		}
	}
	var missing []string
	for _, c := range s.Columns {
		if c.Required && !seen[c.Name] {
			missing = append(missing, strconv.Quote(c.Name))
		}
	}
	if len(missing) > 0 {
		refusals = append(refusals, "the sheet has no "+strings.Join(missing, " or ")+" column")
	}
	sd.Refused = strings.Join(refusals, "; ")
	return cols, warnings
}

// row reads one data row (number n); ok is false for a row with no member value.
func (r *reader) row(s Sheet, cols []header, cells []string, n int) (Row, bool, error) {
	row := Row{Number: n, Cells: map[string]string{}, Members: map[string]string{}}
	for i, h := range cols {
		if h.name == "" {
			continue
		}
		raw := ""
		if i < len(cells) {
			raw = cells[i]
		}
		if !h.known || h.col.Info() {
			row.Cells[h.name] = strings.TrimSpace(raw)
			continue
		}
		ref, err := excelize.CoordinatesToCellName(i+1, n)
		if err != nil {
			return Row{}, false, fmt.Errorf("%s row %d: %w", s.Name, n, err)
		}
		value, warning, err := r.cell(s.Name, ref, h.col, raw)
		if err != nil {
			return Row{}, false, err
		}
		row.Cells[h.name] = value
		if value != "" {
			row.Members[h.col.Member] = value
		}
		if warning != "" {
			row.Warnings = append(row.Warnings, s.Name+"!"+ref+": "+warning)
		}
	}
	// A row of only unreadable cells is kept, so it ends as refused with a reason.
	return row, len(row.Members) > 0 || len(row.Warnings) > 0, nil
}

// warnFormula is the warning on a formula cell with no stored value: it reads as empty.
const warnFormula = "a formula with no stored value reads as empty; importer columns hold values"

// cell reads one member cell: its value as [Normalise] gives it, and its warning.
func (r *reader) cell(sheet, ref string, c Column, raw string) (value, warning string, err error) {
	if strings.TrimSpace(raw) == "" {
		formula, err := r.f.GetCellFormula(sheet, ref)
		if err != nil {
			return "", "", fmt.Errorf("%s!%s: %w", sheet, ref, err)
		}
		if formula == "" {
			return "", "", nil
		}
		typ, err := r.f.GetCellType(sheet, ref)
		if err != nil {
			return "", "", fmt.Errorf("%s!%s: %w", sheet, ref, err)
		}
		if typ == excelize.CellTypeFormula { // computed text that is empty, as a pre-filled formula gives
			return "", "", nil
		}
		return "", warnFormula, nil
	}
	typ, err := r.f.GetCellType(sheet, ref)
	if err != nil {
		return "", "", fmt.Errorf("%s!%s: %w", sheet, ref, err)
	}
	in := cell{kind: kindOf(typ), date1904: r.date1904}
	if in.kind == kindNumber {
		if in.numFmt, err = r.numFmt(sheet, ref); err != nil {
			return "", "", err
		}
	}
	value, warning = normalise(c, raw, in)
	return value, warning, nil
}

// kindOf is how Excel stored a cell of type t: a cell with no type is a number.
func kindOf(t excelize.CellType) cellKind {
	switch t {
	case excelize.CellTypeUnset, excelize.CellTypeNumber:
		return kindNumber
	case excelize.CellTypeBool:
		return kindBool
	case excelize.CellTypeDate:
		return kindDate
	case excelize.CellTypeError:
		return kindError
	default:
		return kindText
	}
}

// builtInFormats are the built-in number formats (by id) that show a date or a percent; any other
// built-in format shows a plain number.
var builtInFormats = map[int]string{
	9: "0%", 10: "0.00%",
	14: "mm-dd-yy", 15: "d-mmm-yy", 16: "d-mmm", 17: "mmm-yy", 22: "m/d/yy hh:mm",
	27: "yyyy-mm-dd", 28: "yyyy-mm-dd", 29: "yyyy-mm-dd", 30: "m/d/yy", 31: "yyyy-mm-dd",
	34: "yyyy-mm-dd", 35: "yyyy-mm-dd", 36: "yyyy-mm-dd", 50: "yyyy-mm-dd", 51: "yyyy-mm-dd",
	52: "yyyy-mm-dd", 53: "yyyy-mm-dd", 54: "yyyy-mm-dd", 57: "yyyy-mm-dd", 58: "yyyy-mm-dd",
}

// numFmt is the number format code of a cell: its custom code, or a code standing for its built-in
// format ("General" for a number format).
func (r *reader) numFmt(sheet, ref string) (string, error) {
	idx, err := r.f.GetCellStyle(sheet, ref)
	if err != nil {
		return "", fmt.Errorf("%s!%s: %w", sheet, ref, err)
	}
	if code, ok := r.numFmts[idx]; ok {
		return code, nil
	}
	style, err := r.f.GetStyle(idx)
	if err != nil {
		return "", fmt.Errorf("%s!%s: %w", sheet, ref, err)
	}
	code := "General"
	switch {
	case style.CustomNumFmt != nil:
		code = *style.CustomNumFmt
	case builtInFormats[style.NumFmt] != "":
		code = builtInFormats[style.NumFmt]
	}
	r.numFmts[idx] = code
	return code, nil
}
