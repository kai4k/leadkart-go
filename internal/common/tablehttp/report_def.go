// report_def.go — a report defined once (report contract v1): the screen's JSON with grouping,
// comparison and sorting, and the files of the same table.

package tablehttp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
)

// The refusals of a report's v1 parameters.
const (
	CodeInvalidGroup        = "invalid_group"
	CodeInvalidCompare      = "invalid_compare"
	CodeCompareNotSupported = "compare_not_supported"
)

// The comparisons of a grouped report.
const (
	ComparePreviousPeriod = "previous_period"
	ComparePreviousYear   = "previous_year"
)

// Dimension is one thing a report's rows can be grouped by.
type Dimension[T any] struct { // arch-test:bare-any-generic — T is a report's row; it is only handed to Value.
	Key, Label string
	// IDName names the group's id in a grouped row's ids, for the drill down; blank for a group that
	// is no record.
	IDName string
	Value  func(T) (id, label string)
}

// Report is one report. The embedded [ListExport] is its request, columns and streamed file: Stem is
// the report's key, Name its title, and Spec lists every column as a sort and group and compare
// among its filters. A report takes from and to.
type Report[T, Q any] struct { // arch-test:bare-any-generic — T is a report's row and Q its query; neither is inspected.
	ListExport[T, Q]
	// Rows reads the period's rows, at most one past [reportperiod.MaxReportRows].
	Rows func(ctx context.Context, q Q) ([]T, error)
	Ref  func(T) *Ref
	// Fail answers an error of Rows.
	Fail       func(http.ResponseWriter, *http.Request, error)
	Dimensions []Dimension[T]
}

// Whole returns the report reading its rows in one go: load reads at most limit of them, and the
// file holds them all, with a Total row.
func (x Report[T, Q]) Whole(load func(ctx context.Context, q Q, limit int) ([]T, error)) Report[T, Q] {
	x.Totals = true
	x.Count = func(ctx context.Context, q Q, limit int) (int, error) {
		rows, err := load(ctx, q, limit)
		return min(len(rows), limit), err
	}
	// shortcut: the file is read as one page, add a keyset when a report outgrows memory
	x.Page = func(ctx context.Context, q Q) ([]T, string, error) {
		rows, err := load(ctx, q, math.MaxInt32)
		return rows, "", err
	}
	// one row past the cap, so a period that does not fit is refused
	x.Rows = func(ctx context.Context, q Q) ([]T, error) { return load(ctx, q, reportperiod.MaxReportRows+1) }
	return x
}

// view is what the v1 parameters of a request ask for.
type view[T any] struct { // arch-test:bare-any-generic — see Dimension.
	group   *Dimension[T]
	compare string
	sort    *listquery.Sort
}

func (x view[T]) derived() bool { return x.group != nil || x.sort != nil }

// reportRow is one row of the table; previous and ids are a grouped row's.
type reportRow struct {
	key      string
	cells    []Cell
	previous []Cell
	ids      map[string]string
	ref      *Ref
}

type reportTable struct {
	columns []ColumnMeta
	rows    []reportRow
}

func badParam(code, param, message string) *Refusal {
	return &Refusal{Status: http.StatusBadRequest, Code: code, Message: message, Fields: map[string][]string{param: {message}}}
}

// view reads group, compare and sort; it writes the problem itself when it refuses.
func (x Report[T, Q]) view(w http.ResponseWriter, r *http.Request) (view[T], bool) {
	var out view[T]
	q := r.URL.Query()
	if key := q.Get("group"); key != "" {
		i := slices.IndexFunc(x.Dimensions, func(d Dimension[T]) bool { return d.Key == key })
		if i < 0 {
			badParam(CodeInvalidGroup, "group", "this report cannot be grouped that way").Write(w)
			return out, false
		}
		out.group = &x.Dimensions[i]
	}
	switch out.compare = q.Get("compare"); out.compare {
	case "":
	case ComparePreviousPeriod, ComparePreviousYear:
		if out.group == nil {
			badParam(CodeCompareNotSupported, "compare", "compare needs a group").Write(w)
			return out, false
		}
	default:
		badParam(CodeInvalidCompare, "compare", "compare is previous_period or previous_year").Write(w)
		return out, false
	}
	if q.Get("sort") != "" {
		option, err := x.Spec.ParseSortQuery(q)
		if err != nil {
			if !httpanswer.ListQueryProblem(w, err) {
				x.Fail(w, r, err)
			}
			return out, false
		}
		out.sort = &option.Sort
		cols := x.columns(x.Columns(0), out.group)
		if !slices.ContainsFunc(cols, func(c ColumnMeta) bool { return c.Key == out.sort.Key }) {
			badParam(listquery.CodeInvalidSort, "sort", "this grouping has no such column").Write(w)
			return out, false
		}
	}
	return out, true
}

// columns is the table's header: the report's own, or the group and the totalled ones.
func (x Report[T, Q]) columns(own []Column[T], group *Dimension[T]) []ColumnMeta {
	var out []ColumnMeta
	if group != nil {
		out = append(out, ColumnMeta{Key: group.Key, Label: group.Label, Kind: KindText, Priority: 1})
	}
	for _, c := range own {
		if group == nil || c.Total {
			out = append(out, c.ColumnMeta)
		}
	}
	for i := range out {
		out[i].Sortable = true
	}
	return out
}

func (x Report[T, Q]) table(own []Column[T], rows []T, group *Dimension[T]) reportTable {
	t := reportTable{columns: x.columns(own, group)}
	if group == nil {
		for _, v := range rows {
			row := reportRow{cells: make([]Cell, len(own))}
			for i, c := range own {
				row.cells[i] = c.Value(v)
			}
			if x.Ref != nil {
				row.ref = x.Ref(v)
			}
			t.rows = append(t.rows, row)
		}
		return t
	}
	var sums []Column[T]
	for _, c := range own {
		if c.Total {
			sums = append(sums, c)
		}
	}
	at := map[string]int{}
	for _, v := range rows {
		id, label := group.Value(v)
		i, seen := at[id]
		if !seen {
			i = len(t.rows)
			at[id] = i
			row := reportRow{key: id, cells: []Cell{Text(label)}, ids: map[string]string{}}
			for _, c := range sums {
				row.cells = append(row.cells, Cell{kind: c.Kind, set: true})
			}
			if group.IDName != "" && id != "" {
				row.ids[group.IDName] = id
			}
			t.rows = append(t.rows, row)
		}
		for n, c := range sums {
			t.rows[i].cells[n+1].n += c.Value(v).n
		}
	}
	return t
}

// compare sets each grouped row's previous cells; a group only the previous period has is added
// with zeroes.
func (t *reportTable) compare(previous reportTable) {
	zero := func(like reportRow) []Cell {
		out := slices.Clone(like.cells)
		for i, c := range t.columns {
			if c.Total {
				out[i].n = 0
			}
		}
		return out
	}
	before := map[string]reportRow{}
	for _, r := range previous.rows {
		before[r.key] = r
	}
	for i, r := range t.rows {
		if p, ok := before[r.key]; ok {
			t.rows[i].previous = p.cells
			delete(before, r.key)
		} else {
			t.rows[i].previous = zero(r)
		}
	}
	for _, p := range previous.rows {
		if _, left := before[p.key]; left {
			t.rows = append(t.rows, reportRow{key: p.key, cells: zero(p), previous: p.cells, ids: p.ids})
		}
	}
	for i := range t.columns {
		t.columns[i].Compare = t.columns[i].Total
	}
}

// sort orders the rows by one column: empty values last either way, ties by group key.
func (t *reportTable) sort(by listquery.Sort) {
	col := slices.IndexFunc(t.columns, func(c ColumnMeta) bool { return c.Key == by.Key })
	empty := func(c Cell) bool { return !c.set || (c.kind == KindText && c.text == "") }
	slices.SortStableFunc(t.rows, func(a, b reportRow) int {
		x, y := a.cells[col], b.cells[col]
		switch {
		case empty(x) && empty(y):
			return cmp.Compare(a.key, b.key)
		case empty(x):
			return 1
		case empty(y):
			return -1
		}
		var n int
		switch x.kind {
		case KindText:
			n = strings.Compare(strings.ToLower(x.text), strings.ToLower(y.text))
		case KindDate:
			n = x.date.Compare(y.date)
		case KindFlag:
			n = strings.Compare(x.CSV(), y.CSV())
		default:
			n = cmp.Compare(x.n, y.n)
		}
		if by.Dir == listquery.Desc {
			n = -n
		}
		return cmp.Or(n, cmp.Compare(a.key, b.key))
	})
}

// comparedPeriod is the period p is compared with.
func comparedPeriod(mode string, p reportperiod.Period) reportperiod.Period {
	if mode == ComparePreviousYear {
		return p.PreviousYear()
	}
	return p.Previous()
}

// load reads and builds the table of a parsed request; the compared period is read through the same
// parser, so it carries the same filters and the same caller's scope.
func (x Report[T, Q]) load(w http.ResponseWriter, r *http.Request, list Q, v view[T], own []Column[T], period reportperiod.Period) (reportTable, bool) {
	read := func(q Q, group *Dimension[T]) (reportTable, bool) {
		rows, err := x.Rows(r.Context(), q)
		if err != nil {
			x.Fail(w, r, err)
			return reportTable{}, false
		}
		if len(rows) > reportperiod.MaxReportRows {
			tooManyRows().Write(w)
			return reportTable{}, false
		}
		return x.table(own, rows, group), true
	}
	t, ok := read(list, v.group)
	if !ok {
		return t, false
	}
	if v.compare != "" {
		before := comparedPeriod(v.compare, period)
		asked := r.URL.Query()
		asked.Set("from", before.From.Format(time.DateOnly))
		asked.Set("to", before.To.Format(time.DateOnly))
		again := r.Clone(r.Context())
		again.URL.RawQuery = asked.Encode()
		q, ok := x.Request(w, again)
		if !ok {
			return t, false
		}
		previous, ok := read(q, v.group)
		if !ok {
			return t, false
		}
		t.compare(previous)
	}
	if v.sort != nil {
		t.sort(*v.sort)
	}
	return t, true
}

func tooManyRows() *Refusal {
	return &Refusal{
		Status: http.StatusUnprocessableEntity, Code: CodeReportTooLarge,
		Message: "too many rows for one report; ask for a shorter period", MaxRows: reportperiod.MaxReportRows,
	}
}

type dimensionDto struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

type sortDto struct {
	Key string        `json:"key"`
	Dir listquery.Dir `json:"dir"`
}

type reportV1Dto struct {
	reportDto
	Dimensions    []dimensionDto   `json:"dimensions,omitzero"`
	Group         string           `json:"group,omitempty"`
	Sort          *sortDto         `json:"sort,omitzero"`
	ComparePeriod *periodDto       `json:"compare_period,omitzero"`
	CompareTotals map[string]int64 `json:"compare_totals,omitzero"`
}

func periodOf(p reportperiod.Period) periodDto {
	return periodDto{From: p.From.Format(time.DateOnly), To: p.To.Format(time.DateOnly)}
}

// Screen answers the report's JSON.
func (x Report[T, Q]) Screen(ex *Exporter) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		list, ok := x.Request(w, r)
		if !ok {
			return
		}
		v, ok := x.view(w, r)
		if !ok {
			return
		}
		period, refusal := ParsePeriod(r.URL.Query())
		if refusal != nil {
			refusal.Write(w)
			return
		}
		t, ok := x.load(w, r, list, v, x.Columns(0), period)
		if !ok {
			return
		}
		out := reportV1Dto{reportDto: reportDto{
			Key: x.Stem, Title: x.Name, Period: periodOf(period), GeneratedAt: ex.now().UTC(),
			Columns: t.columns, Rows: make([]map[string]any, len(t.rows)), Totals: map[string]int64{}, RowCount: len(t.rows),
		}}
		for _, d := range x.Dimensions {
			out.Dimensions = append(out.Dimensions, dimensionDto{Key: d.Key, Label: d.Label})
		}
		if v.group != nil {
			out.Group = v.group.Key
		}
		if v.sort != nil {
			out.Sort = &sortDto{Key: v.sort.Key, Dir: v.sort.Dir}
		}
		if v.compare != "" {
			before := periodOf(comparedPeriod(v.compare, period))
			out.ComparePeriod, out.CompareTotals = &before, map[string]int64{}
		}
		for _, c := range t.columns {
			if c.Total {
				out.Totals[c.Key] = 0
				if v.compare != "" {
					out.CompareTotals[c.Key] = 0
				}
			}
		}
		fillRows(&out, t, v.group != nil)
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// fillRows writes each row, with what it is compared against, and adds up the totals.
func fillRows(out *reportV1Dto, t reportTable, grouped bool) {
	for i, row := range t.rows {
		m := map[string]any{}
		for n, c := range t.columns {
			m[c.Key] = row.cells[n].JSON()
			if c.Total {
				out.Totals[c.Key] += row.cells[n].n
			}
		}
		if row.ref != nil {
			m[refKey] = row.ref
		}
		if grouped {
			m["key"], m["ids"] = row.key, row.ids
		}
		if row.previous != nil {
			before, delta, bps := map[string]int64{}, map[string]int64{}, map[string]any{}
			for n, c := range t.columns {
				if !c.Total {
					continue
				}
				now, was := row.cells[n].n, row.previous[n].n
				before[c.Key], delta[c.Key], bps[c.Key] = was, now-was, nil
				if was != 0 {
					bps[c.Key] = (now - was) * 10_000 / was
				}
				out.CompareTotals[c.Key] += was
			}
			m["compare"], m["delta"], m["delta_bps"] = before, delta, bps
		}
		out.Rows[i] = m
	}
}

// ExportHandler records an ask for the report's file, refusing now what the build would.
func (x Report[T, Q]) ExportHandler(ex *Exporter, requests Requester) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refused := func() {
			x.Note(r.Context(), Outcome{Format: FormatCSV, Params: AuditParams(r.URL.Query(), x.Spec, x.TextParams), Refused: true})
		}
		list, ok := x.Request(w, r)
		if !ok {
			refused()
			return
		}
		v, ok := x.view(w, r)
		if !ok {
			refused()
			return
		}
		derived := v.derived() || r.URL.Query().Get("format") == string(FormatPDF)
		ex.Accept(w, r, requests, AcceptSpec{
			Route: x.Route, Name: x.Name, Formats: []Format{FormatCSV, FormatXLSX, FormatPDF},
			List: x.Spec, TextParams: x.TextParams, Note: x.Note,
			Probe: func(ctx context.Context, limit int) (int, error) {
				if derived {
					// a derived file is built whole, so it takes the screen's cap
					limit = max(limit, reportperiod.MaxReportRows+1)
				}
				n, err := x.Count(ctx, list, limit)
				switch {
				case err != nil && x.Refusal != nil:
					return 0, x.Refusal(err)
				case err != nil:
					return 0, err
				case derived && n > reportperiod.MaxReportRows:
					return 0, tooManyRows()
				case v.group != nil:
					// the file holds the groups, never more than the rows just counted
					return 0, nil
				}
				return n, nil
			},
		})
	})
}

// Builder writes the file of a stored ask: the list's streamed file, or the grouped, sorted or
// printed table.
func (x Report[T, Q]) Builder(ex *Exporter) Builder {
	out := x.ListExport.Builder(ex)
	streamed := out.Build
	out.Build = func(ctx context.Context, format Format, q url.Values, w io.Writer) (Built, error) {
		if format != FormatPDF && q.Get("group") == "" && q.Get("sort") == "" {
			return streamed(ctx, format, q, w)
		}
		built, err := x.build(ctx, ex, format, q, w)
		if err != nil {
			return Built{}, fmt.Errorf("%s export: %w", x.Stem, err)
		}
		return built, nil
	}
	return out
}

func (x Report[T, Q]) build(ctx context.Context, ex *Exporter, format Format, asked url.Values, w io.Writer) (Built, error) {
	offset, err := x.Offset(ctx)
	if err != nil {
		return Built{}, err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, "/?"+asked.Encode(), nil)
	if err != nil {
		return Built{}, fmt.Errorf("report request: %w", err)
	}
	stale := func() (Built, error) {
		return Built{}, errors.New("the stored ask no longer reads as a report request")
	}
	list, ok := x.Request(discardResponse{}, r)
	if !ok {
		return stale()
	}
	v, ok := x.view(discardResponse{}, r)
	if !ok {
		return stale()
	}
	period, refusal := ParsePeriod(asked)
	if refusal != nil {
		return stale()
	}
	t, ok := x.load(discardResponse{}, r, list, v, x.Columns(offset), period)
	if !ok {
		return Built{}, errors.New("the report could not be read")
	}
	columns := t.fileColumns()
	rows := 0
	if format == FormatPDF {
		rows, err = x.print(ctx, ex, w, period, columns, t.rows)
	} else {
		rows, err = WriteList(ctx, w, format, Export[reportRow]{
			Stem: x.Stem, Sheet: x.Name, List: x.Spec, Columns: columns, TextParams: x.TextParams, Totals: x.Totals,
		}, func(_ context.Context, yield func(reportRow) bool) error {
			for _, row := range t.rows {
				if !yield(row) {
					break
				}
			}
			return nil
		})
	}
	if err != nil {
		return Built{}, err
	}
	return Built{FileName: ex.FileName(x.Stem, format, offset), ContentType: ContentType(format), Rows: rows}, nil
}

// fileColumns are the table's columns in a file; a compared one is followed by its previous value
// and the change.
func (t reportTable) fileColumns() []Column[reportRow] {
	var out []Column[reportRow]
	for i, c := range t.columns {
		out = append(out, Column[reportRow]{ColumnMeta: c, Value: func(r reportRow) Cell { return r.cells[i] }})
		if !c.Compare {
			continue
		}
		before, change := c, c
		before.Key, before.Label = c.Key+"_prev", c.Label+" (prev)"
		change.Key, change.Label = c.Key+"_change", c.Label+" change"
		out = append(out,
			Column[reportRow]{ColumnMeta: before, Value: func(r reportRow) Cell { return r.previous[i] }},
			Column[reportRow]{ColumnMeta: change, Value: func(r reportRow) Cell {
				return Cell{kind: c.Kind, n: r.cells[i].n - r.previous[i].n, set: true}
			}})
	}
	return out
}

func (x Report[T, Q]) print(ctx context.Context, ex *Exporter, w io.Writer, period reportperiod.Period, columns []Column[reportRow], rows []reportRow) (int, error) {
	if ex.print == nil {
		return 0, errors.New("tablehttp: this exporter prints no PDF")
	}
	if len(rows) > MaxPDFRows {
		return 0, errOverCap
	}
	out := reportperiod.Printout{Title: x.Name, From: period.From, To: period.To}
	sums := make([]Cell, len(columns))
	for i, c := range columns {
		out.Columns = append(out.Columns, reportperiod.PrintColumn{Label: c.Label, Number: c.Kind != KindText && c.Kind != KindDate})
		sums[i] = Cell{kind: c.Kind, set: c.Total}
	}
	for _, row := range rows {
		values := make([]string, len(columns))
		for i, c := range columns {
			cell := c.Value(row)
			values[i] = cell.CSV()
			if c.Total {
				sums[i].n += cell.n
			}
		}
		out.Rows = append(out.Rows, values)
	}
	if x.Totals {
		for _, sum := range sums {
			out.Totals = append(out.Totals, sum.CSV())
		}
		if len(sums) > 0 && !sums[0].set {
			out.Totals[0] = "Total"
		}
	}
	pdf, err := ex.print(ctx, out)
	if err != nil {
		return 0, fmt.Errorf("print: %w", err)
	}
	if _, err := w.Write(pdf); err != nil {
		return 0, fmt.Errorf("write pdf: %w", err)
	}
	return len(rows), nil
}

// ReportSorts offers every column of a report in both directions, for its spec.
func ReportSorts[T any](cols []Column[T]) []listquery.SortOption { // arch-test:bare-any-generic — only the columns' keys are read.
	var out []listquery.SortOption
	for _, c := range cols {
		out = append(out,
			listquery.SortOption{Sort: listquery.Sort{Key: c.Key, Dir: listquery.Asc}},
			listquery.SortOption{Sort: listquery.Sort{Key: c.Key, Dir: listquery.Desc}})
	}
	return out
}
