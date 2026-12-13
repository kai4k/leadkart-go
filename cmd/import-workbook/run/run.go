// Package run lands a read workbook sheet by sheet: every sheet's dry run first, in link order,
// then (unless it is a dry run) every sheet's commit in the same order, with the same chunks and
// import ids. It prints each sheet's counts and writes the result workbook.
package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/leadkart/leadkart-go/cmd/import-workbook/client"
	"github.com/leadkart/leadkart-go/cmd/import-workbook/workbook"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

// MaxChunkBytes bounds a chunk's encoded body: the API refuses a body of 1 MiB or more (413
// import_chunk_too_large), and the web importer sends at most this much too.
const MaxChunkBytes = 960_000

// Lander lands one chunk of a kind (client.Client).
type Lander interface {
	Land(ctx context.Context, kind string, req client.Request) (client.Answer, error)
}

// Options are one run's choices.
type Options struct {
	// DryRun runs the dry runs only: nothing is written.
	DryRun bool
	// FileName is the workbook's file name, sent with every chunk.
	FileName string
	// Out takes the per-sheet lines.
	Out io.Writer
	// ResultPath is where the result workbook is written; "" writes none.
	ResultPath string
	// GSTRates reads the company's active GST rates, for the summary's warning of a GST % the products use
	// that the company has no rate for; nil checks nothing.
	GSTRates GSTRates
}

// SheetSummary is one (sheet, kind)'s outcome: a sheet that lands as two kinds has two.
type SheetSummary struct {
	Sheet, Kind, ImportID                    string
	Created, Incomplete, AlreadyThere, ToFix int
	// Refused is why the sheet was not imported ("" when it was).
	Refused string
}

// sheetRun is one sheet through the run: the kinds it lands as, in link order, and the rows no kind
// takes, which the importer answers itself.
type sheetRun struct {
	data  workbook.SheetData
	kinds []*kindRun
	// local is each row's own answer, State "" for a row a kind takes: a row whose party kind names no
	// kind is to fix here, before anything is sent.
	local []client.Landed
}

// kindRun is one (sheet, kind) through the run: its own import, the sheet's rows it takes as the
// members its route carries, its chunks (row ranges, fixed by the dry run) and each row's latest outcome.
type kindRun struct {
	sheet    *sheetRun
	route    workbook.KindRoute
	rows     []int               // the sheet's row indexes this kind takes
	payload  []map[string]string // each of those rows as the route carries it
	importID string
	chunks   [][2]int
	outcomes []client.Landed // by position in rows; State "" until the row is answered
	// takes are the values each row takes, by position, as its chunk's first dry run answered them (before
	// any assume_taken); taken is what the earlier chunks of the pass took (value to the source key of the
	// row that took it first), and keyLen the longest encoded source key of the kind's rows.
	takes  [][]string
	taken  map[string]string
	keyLen int
}

func newSheetRun(d workbook.SheetData) *sheetRun {
	s := &sheetRun{data: d, local: make([]client.Landed, len(d.Rows))}
	for _, route := range d.Sheet.Kinds {
		s.kinds = append(s.kinds, &kindRun{sheet: s, route: route})
	}
	for i, r := range d.Rows {
		taken := false
		for _, k := range s.kinds {
			if k.route.Filter == nil || k.route.Filter(r.Members) {
				k.rows = append(k.rows, i)
				k.payload = append(k.payload, k.route.Carry(r.Members))
				taken = true
			}
		}
		if !taken && d.Refused == "" {
			s.local[i] = unrouted(d.Sheet.RoutedBy, r.Members)
		}
	}
	for _, k := range s.kinds {
		k.outcomes, k.takes, k.taken = make([]client.Landed, len(k.rows)), make([][]string, len(k.rows)), map[string]string{}
		for _, row := range k.payload {
			if n, err := encodedLen(row[memberSourceKey]); err == nil && n > k.keyLen {
				k.keyLen = n
			}
		}
	}
	return s
}

// unrouted is the answer for a row no kind takes: the member that routes it is blank (required) or
// names no kind (invalid), the judgement Go makes of a party kind, made here where the routing is.
func unrouted(member string, row map[string]string) client.Landed {
	code := "invalid"
	if strings.TrimSpace(row[member]) == "" {
		code = "required"
	}
	return client.Landed{SourceKey: row[memberSourceKey], State: bulkimport.StateToFix, Reasons: []bulkimport.Reason{{Code: code, Field: member}}}
}

// Import lands b. The dry runs go first, every sheet's kinds in link order, in chunks of at most
// bulkimport.MaxRows rows and [MaxChunkBytes] bytes; each dry-run chunk assumes the parent keys its
// rows link to that passed the earlier kinds' dry runs, and its own kind's keys that passed
// earlier chunks and that it repeats. A dry-run chunk whose rows take a value an earlier chunk took
// (takes) is sent again carrying it (assume_taken), so its answer is the commit's ([kindRun.again]). Then,
// unless opt.DryRun, the commits, with the same chunks and import ids, each carrying what the earlier
// commits took that its rows take. A refused sheet is skipped and named. A failed dry run stops the run
// before any commit; a failed commit stops it there (a re-run answers the landed rows already there). A commit
// into a company whose settings are not seeded yet is refused before anything is sent (gstCheck).
func Import(ctx context.Context, l Lander, b *workbook.Book, opt Options) ([]SheetSummary, error) {
	runs := make([]*sheetRun, len(b.Sheets))
	for i, s := range b.Sheets {
		runs[i] = newSheetRun(s)
	}
	gst, err := gstCheck(ctx, opt.GSTRates, runs, opt.DryRun)
	if err != nil {
		err = fmt.Errorf("%w; nothing was written", err)
	} else {
		err = dryRuns(ctx, l, runs, opt.FileName)
	}
	if err == nil && !opt.DryRun {
		err = commits(ctx, l, runs, opt.FileName)
	}
	sums := summarise(runs)
	printSummaries(opt.Out, runs, sums, opt.DryRun, err, gst)
	if opt.ResultPath != "" {
		if werr := writeResult(opt.ResultPath, runs, opt.FileName, opt.DryRun); werr != nil {
			err = errors.Join(err, werr)
		}
	}
	return sums, err
}

// sendable reports whether the kind is sent: its sheet read, and rows taking it.
func (k *kindRun) sendable() bool { return k.sheet.data.Refused == "" && len(k.rows) > 0 }

// number is the sheet row number of the kind's row at position p.
func (k *kindRun) number(p int) int { return k.sheet.data.Rows[k.rows[p]].Number }

func dryRuns(ctx context.Context, l Lander, runs []*sheetRun, fileName string) error {
	passed := map[string]map[string]bool{} // kind → the keys that passed a dry run
	for _, s := range runs {
		for _, k := range s.kinds {
			if !k.sendable() {
				continue
			}
			kind := k.route.Kind
			for start := 0; start < len(k.rows); {
				req, end, err := k.nextChunk(start, len(k.rows), fileName, passed, nil)
				if err != nil {
					return fmt.Errorf("%w; nothing was written", err)
				}
				ans, err := land(ctx, l, k, start, end, req)
				if err != nil {
					return fmt.Errorf("dry run of %s, rows %d to %d: %w; nothing was written", k.label(), k.number(start), k.number(end-1), err)
				}
				if k.importID == "" {
					k.importID = ans.ImportID
				}
				if end, err = k.again(ctx, l, start, end, fileName, passed); err != nil {
					return fmt.Errorf("dry run of %s, rows %d to %d: %w; nothing was written", k.label(), k.number(start), k.number(end-1), err)
				}
				for i := start; i < end; i++ {
					if st := k.outcomes[i].State; st == bulkimport.StateCreated || st == bulkimport.StateIncomplete {
						addKey(passed, kind, k.payload[i][memberSourceKey])
					}
				}
				k.keepTaken(start, end)
				k.chunks = append(k.chunks, [2]int{start, end})
				start = end
			}
		}
	}
	return nil
}

func commits(ctx context.Context, l Lander, runs []*sheetRun, fileName string) error {
	for _, s := range runs {
		for _, k := range s.kinds {
			clear(k.outcomes) // a row the commit does not reach has no outcome: the dry run's is not what landed
			clear(k.taken)    // what the commits took, as they land
			for n, c := range k.chunks {
				req := client.Request{ImportID: k.importID, FileName: fileName, LastChunk: n == len(k.chunks)-1, Rows: k.payload[c[0]:c[1]],
					AssumeTaken: k.assumeTaken(c[0], c[1])}
				if _, err := land(ctx, l, k, c[0], c[1], req); err != nil {
					return fmt.Errorf("commit of %s, rows %d to %d: %w; the rows before were imported, run the workbook again to go on (they answer already there)",
						k.label(), k.number(c[0]), k.number(c[1]-1), err)
				}
				k.keepTaken(c[0], c[1])
			}
		}
	}
	return nil
}

// label names the kind in a message: the sheet, and the kind when the sheet lands as several.
func (k *kindRun) label() string {
	if len(k.sheet.kinds) > 1 {
		return k.sheet.data.Sheet.Name + " (" + k.route.Kind + ")"
	}
	return k.sheet.data.Sheet.Name
}

// land sends rows [start, end) of k and keeps each row's outcome.
func land(ctx context.Context, l Lander, k *kindRun, start, end int, req client.Request) (client.Answer, error) {
	ans, err := l.Land(ctx, k.route.Kind, req)
	if err != nil {
		return client.Answer{}, err
	}
	if len(ans.Results) != end-start {
		return client.Answer{}, fmt.Errorf("the answer names %d rows for %d sent", len(ans.Results), end-start)
	}
	for _, r := range ans.Results {
		if r.Index < 0 || r.Index >= end-start {
			return client.Answer{}, fmt.Errorf("the answer names row %d of a chunk of %d", r.Index, end-start)
		}
		k.outcomes[start+r.Index] = r
	}
	return ans, nil
}

const memberSourceKey = "source_key"

func addKey(set map[string]map[string]bool, kind, key string) {
	if key == "" {
		return
	}
	if set[kind] == nil {
		set[kind] = map[string]bool{}
	}
	set[kind][key] = true
}

// link is one link column: the member and the kind of the parent it names.
type link struct {
	member string
	parent bulkimport.Kind
}

// links are each kind's link columns (docs/import/workbook-v1.md, "Source key"): the Orders account
// links the customer of its own key, an opening bill links the party of its kind.
var links = map[bulkimport.Kind][]link{
	bulkimport.KindProducts: {{"manufacturer_key", bulkimport.KindSuppliers}},
	bulkimport.KindBatches: {
		{"product_key", bulkimport.KindProducts},
		{"manufacturer_key", bulkimport.KindSuppliers},
	},
	bulkimport.KindCustomerAccounts:   {{memberSourceKey, bulkimport.KindCustomers}},
	bulkimport.KindOpeningReceivables: {{"party_key", bulkimport.KindCustomerAccounts}},
	bulkimport.KindOpeningPayables:    {{"party_key", bulkimport.KindSuppliers}},
}

// assumed is a key a chunk assumes, of kind.
type assumed struct{ kind, key string }

// assumes are the keys row asks its chunk to assume that the chunk does not hold yet: its parents
// that passed an earlier kind's dry run, and its own key when an earlier chunk passed it.
func assumes(kind string, row map[string]string, passed map[string]map[string]bool, held map[string]map[string]bool) []assumed {
	var out []assumed
	add := func(k, key string) {
		if key != "" && passed[k][key] && !held[k][key] {
			out = append(out, assumed{kind: k, key: key})
		}
	}
	for _, ln := range links[bulkimport.Kind(kind)] {
		add(string(ln.parent), row[ln.member])
	}
	add(kind, row[memberSourceKey])
	return out
}

// nextChunk is the dry-run chunk of k from row position start, ending at limit at most: as many rows as fit
// [MaxChunkBytes] and bulkimport.MaxRows (and their assume_keys within bulkimport.MaxAssumeKeys), with its
// end. extra, when not nil, is what each row may add to the request besides (its bytes, and its values
// within bulkimport.MaxAssumeTaken): the assume_taken it may send back ([kindRun.takenCost]).
func (k *kindRun) nextChunk(start, limit int, fileName string, passed map[string]map[string]bool, extra func(p int) (bytes, values int)) (client.Request, int, error) {
	kind := k.route.Kind
	envelope, err := encodedLen(client.Request{DryRun: true, ImportID: "00000000-0000-0000-0000-000000000000", FileName: fileName, Rows: []map[string]string{}})
	if err != nil {
		return client.Request{}, 0, err
	}
	size, keys, values := envelope+len(`,"assume_keys":{}`), 0, 0
	if extra != nil {
		size += len(`,"assume_taken":{}`)
	}
	held := map[string]map[string]bool{}
	var order []assumed
	end := start
	for ; end < limit && end-start < bulkimport.MaxRows; end++ {
		row := k.payload[end]
		cost, err := encodedLen(row)
		if err != nil {
			return client.Request{}, 0, err
		}
		cost++ // the comma before it
		vals := 0
		if extra != nil {
			b, v := extra(end)
			cost, vals = cost+b, v
		}
		adds := assumes(kind, row, passed, held)
		for _, a := range adds {
			n, _ := encodedLen(a.key)
			cost += n + 1
			if held[a.kind] == nil {
				kn, _ := encodedLen(a.kind)
				cost += kn + len(`:[],`)
			}
		}
		if size+cost >= MaxChunkBytes || keys+len(adds) > bulkimport.MaxAssumeKeys || values+vals > bulkimport.MaxAssumeTaken {
			if end == start {
				return client.Request{}, 0, fmt.Errorf("%s row %d is over the %d bytes one request may carry", k.sheet.data.Sheet.Name, k.number(end), MaxChunkBytes)
			}
			break
		}
		size, keys, values = size+cost, keys+len(adds), values+vals
		for _, a := range adds {
			addKey(held, a.kind, a.key)
			order = append(order, a)
		}
	}
	req := client.Request{DryRun: true, ImportID: k.importID, FileName: fileName, LastChunk: end == len(k.rows), Rows: k.payload[start:end]}
	for _, a := range order {
		if req.AssumeKeys == nil {
			req.AssumeKeys = map[string][]string{}
		}
		req.AssumeKeys[a.kind] = append(req.AssumeKeys[a.kind], a.key)
	}
	return req, end, nil
}

func encodedLen(v any) (int, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return 0, fmt.Errorf("encode a chunk: %w", err)
	}
	return len(b), nil
}

// tally counts outcomes by state into sum.
func (sum *SheetSummary) tally(outcomes []client.Landed) {
	for _, o := range outcomes {
		switch o.State {
		case bulkimport.StateCreated:
			sum.Created++
		case bulkimport.StateIncomplete:
			sum.Incomplete++
		case bulkimport.StateAlreadyThere:
			sum.AlreadyThere++
		case bulkimport.StateToFix:
			sum.ToFix++
		}
	}
}

// summarise is one summary per (sheet, kind), in run order, then one with an empty Kind for a sheet's
// rows no kind took (answered to fix by the importer), when it has any.
func summarise(runs []*sheetRun) []SheetSummary {
	out := make([]SheetSummary, 0, len(runs))
	for _, s := range runs {
		for _, k := range s.kinds {
			sum := SheetSummary{Sheet: s.data.Sheet.Name, Kind: k.route.Kind, ImportID: k.importID, Refused: s.data.Refused}
			sum.tally(k.outcomes)
			out = append(out, sum)
		}
		if sum := (SheetSummary{Sheet: s.data.Sheet.Name}); s.unroutedCount() > 0 {
			sum.tally(s.local)
			out = append(out, sum)
		}
	}
	return out
}

// unroutedCount is the number of rows no kind took.
func (s *sheetRun) unroutedCount() int {
	n := 0
	for _, o := range s.local {
		if o.State != "" {
			n++
		}
	}
	return n
}

func printSummaries(w io.Writer, runs []*sheetRun, sums []SheetSummary, dryRun bool, err error, warning string) {
	if w == nil {
		return
	}
	if dryRun && err == nil {
		_, _ = fmt.Fprintln(w, "Dry run: nothing was written.")
	}
	i := 0
	for _, r := range runs {
		if r.data.Refused != "" {
			_, _ = fmt.Fprintf(w, "%s: refused, %s; not imported\n", r.data.Sheet.Name, r.data.Refused)
			i += len(r.kinds)
			continue
		}
		for _, k := range r.kinds {
			s := sums[i]
			i++
			switch {
			case len(r.data.Rows) == 0:
				_, _ = fmt.Fprintf(w, "%s: no rows\n", k.label())
			case len(k.rows) == 0:
				_, _ = fmt.Fprintf(w, "%s: no rows of this kind\n", k.label())
			case s.ImportID == "":
				_, _ = fmt.Fprintf(w, "%s: not sent\n", k.label())
			default:
				_, _ = fmt.Fprintf(w, "%s: %s\n", k.label(), s.counts())
			}
		}
		if r.unroutedCount() > 0 {
			s := sums[i]
			i++
			_, _ = fmt.Fprintf(w, "%s (no %s): %s\n", r.data.Sheet.Name, r.data.Sheet.RoutedBy, s.counts())
		}
	}
	if warning != "" {
		_, _ = fmt.Fprintln(w, warning)
	}
}

func (s SheetSummary) counts() string {
	return fmt.Sprintf("created %d · incomplete %d · already there %d · to fix %d", s.Created, s.Incomplete, s.AlreadyThere, s.ToFix)
}
