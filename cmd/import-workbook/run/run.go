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

// SheetSummary is one sheet's outcome.
type SheetSummary struct {
	Sheet, Kind, ImportID                    string
	Created, Incomplete, AlreadyThere, ToFix int
	// Refused is why the sheet was not imported ("" when it was).
	Refused string
}

// sheetRun is one sheet through the run: its chunks (row ranges, fixed by the dry run) and every
// row's latest outcome.
type sheetRun struct {
	data     workbook.SheetData
	importID string
	chunks   [][2]int
	outcomes []client.Landed // by row; State "" until the row is answered
}

// Import lands b. The dry runs go first, every sheet in link order, in chunks of at most
// bulkimport.MaxRows rows and [MaxChunkBytes] bytes; each dry-run chunk assumes the parent keys its
// rows link to that passed the earlier sheets' dry runs, and its own sheet's keys that passed
// earlier chunks and that it repeats. Then, unless opt.DryRun, the commits, with the same chunks
// and import ids. A refused sheet is skipped and named. A failed dry run stops the run before any
// commit; a failed commit stops it there (a re-run answers the landed rows already there). A commit
// into a company whose settings are not seeded yet is refused before anything is sent (gstCheck).
func Import(ctx context.Context, l Lander, b *workbook.Book, opt Options) ([]SheetSummary, error) {
	runs := make([]*sheetRun, len(b.Sheets))
	for i, s := range b.Sheets {
		runs[i] = &sheetRun{data: s, outcomes: make([]client.Landed, len(s.Rows))}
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

// sendable reports whether the sheet is sent: read, with rows.
func (s *sheetRun) sendable() bool { return s.data.Refused == "" && len(s.data.Rows) > 0 }

func dryRuns(ctx context.Context, l Lander, runs []*sheetRun, fileName string) error {
	passed := map[string]map[string]bool{} // kind → the keys that passed a dry run
	for _, s := range runs {
		if !s.sendable() {
			continue
		}
		kind := s.data.Sheet.Kind
		for start := 0; start < len(s.data.Rows); {
			req, end, err := s.nextChunk(start, fileName, passed)
			if err != nil {
				return fmt.Errorf("%w; nothing was written", err)
			}
			ans, err := land(ctx, l, s, start, end, req)
			if err != nil {
				return fmt.Errorf("dry run of %s, rows %d to %d: %w; nothing was written", s.data.Sheet.Name, s.data.Rows[start].Number, s.data.Rows[end-1].Number, err)
			}
			if s.importID == "" {
				s.importID = ans.ImportID
			}
			for i := start; i < end; i++ {
				if st := s.outcomes[i].State; st == bulkimport.StateCreated || st == bulkimport.StateIncomplete {
					addKey(passed, kind, s.data.Rows[i].Members[memberSourceKey])
				}
			}
			s.chunks = append(s.chunks, [2]int{start, end})
			start = end
		}
	}
	return nil
}

func commits(ctx context.Context, l Lander, runs []*sheetRun, fileName string) error {
	for _, s := range runs {
		clear(s.outcomes) // a row the commit does not reach has no outcome: the dry run's is not what landed
		for n, c := range s.chunks {
			req := client.Request{ImportID: s.importID, FileName: fileName, LastChunk: n == len(s.chunks)-1, Rows: s.rows(c[0], c[1])}
			if _, err := land(ctx, l, s, c[0], c[1], req); err != nil {
				return fmt.Errorf("commit of %s, rows %d to %d: %w; the rows before were imported, run the workbook again to go on (they answer already there)",
					s.data.Sheet.Name, s.data.Rows[c[0]].Number, s.data.Rows[c[1]-1].Number, err)
			}
		}
	}
	return nil
}

// land sends rows [start, end) of s and keeps each row's outcome.
func land(ctx context.Context, l Lander, s *sheetRun, start, end int, req client.Request) (client.Answer, error) {
	ans, err := l.Land(ctx, s.data.Sheet.Kind, req)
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
		s.outcomes[start+r.Index] = r
	}
	return ans, nil
}

func (s *sheetRun) rows(start, end int) []map[string]string {
	out := make([]map[string]string, 0, end-start)
	for _, r := range s.data.Rows[start:end] {
		out = append(out, r.Members)
	}
	return out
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

// link is one link column: the member and the kind of the parent it names, which for a party key
// depends on the row.
type link struct {
	member string
	parent func(row map[string]string) string
}

func always(kind bulkimport.Kind) func(map[string]string) string {
	return func(map[string]string) string { return string(kind) }
}

// partyKind is the kind an open bill's party key names: Customer or Supplier, in any case.
func partyKind(row map[string]string) string {
	switch strings.ToLower(strings.TrimSpace(row["party_kind"])) {
	case "customer":
		return string(bulkimport.KindCustomerAccounts)
	case "supplier":
		return string(bulkimport.KindSuppliers)
	}
	return ""
}

// kindOpeningBills is the Open bills sheet's kind: one sheet of customer and supplier bills, sent to the
// Orders opening-receivables route, which takes customers' rows only (no party_kind): CLI1 splits the
// sheet by party kind (design 2026-12-12 §4.3, Tasks O3 and CLI1).
const kindOpeningBills = "opening_bills"

// links are each kind's link columns (docs/import/workbook-v1.md, "Source key").
var links = map[string][]link{
	string(bulkimport.KindProducts): {{member: "manufacturer_key", parent: always(bulkimport.KindSuppliers)}},
	string(bulkimport.KindBatches): {
		{member: "product_key", parent: always(bulkimport.KindProducts)},
		{member: "manufacturer_key", parent: always(bulkimport.KindSuppliers)},
	},
	kindOpeningBills: {{member: "party_key", parent: partyKind}},
}

// assumed is a key a chunk assumes, of kind.
type assumed struct{ kind, key string }

// assumes are the keys row asks its chunk to assume that the chunk does not hold yet: its parents
// that passed an earlier sheet's dry run, and its own key when an earlier chunk passed it.
func assumes(kind string, row map[string]string, passed map[string]map[string]bool, held map[string]map[string]bool) []assumed {
	var out []assumed
	add := func(k, key string) {
		if key != "" && passed[k][key] && !held[k][key] {
			out = append(out, assumed{kind: k, key: key})
		}
	}
	for _, ln := range links[kind] {
		add(ln.parent(row), row[ln.member])
	}
	add(kind, row[memberSourceKey])
	return out
}

// nextChunk is the dry-run chunk of s from row start: as many rows as fit [MaxChunkBytes] and
// bulkimport.MaxRows (and their assume_keys within bulkimport.MaxAssumeKeys), with its end.
func (s *sheetRun) nextChunk(start int, fileName string, passed map[string]map[string]bool) (client.Request, int, error) {
	kind := s.data.Sheet.Kind
	envelope, err := encodedLen(client.Request{DryRun: true, ImportID: "00000000-0000-0000-0000-000000000000", FileName: fileName, Rows: []map[string]string{}})
	if err != nil {
		return client.Request{}, 0, err
	}
	size, keys := envelope+len(`,"assume_keys":{}`), 0
	held := map[string]map[string]bool{}
	var order []assumed
	end := start
	for ; end < len(s.data.Rows) && end-start < bulkimport.MaxRows; end++ {
		row := s.data.Rows[end].Members
		cost, err := encodedLen(row)
		if err != nil {
			return client.Request{}, 0, err
		}
		cost++ // the comma before it
		adds := assumes(kind, row, passed, held)
		for _, a := range adds {
			n, _ := encodedLen(a.key)
			cost += n + 1
			if held[a.kind] == nil {
				kn, _ := encodedLen(a.kind)
				cost += kn + len(`:[],`)
			}
		}
		if size+cost >= MaxChunkBytes || keys+len(adds) > bulkimport.MaxAssumeKeys {
			if end == start {
				return client.Request{}, 0, fmt.Errorf("%s row %d is over the %d bytes one request may carry", s.data.Sheet.Name, s.data.Rows[end].Number, MaxChunkBytes)
			}
			break
		}
		size, keys = size+cost, keys+len(adds)
		for _, a := range adds {
			addKey(held, a.kind, a.key)
			order = append(order, a)
		}
	}
	req := client.Request{DryRun: true, ImportID: s.importID, FileName: fileName, LastChunk: end == len(s.data.Rows), Rows: s.rows(start, end)}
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

func summarise(runs []*sheetRun) []SheetSummary {
	out := make([]SheetSummary, 0, len(runs))
	for _, s := range runs {
		sum := SheetSummary{Sheet: s.data.Sheet.Name, Kind: s.data.Sheet.Kind, ImportID: s.importID, Refused: s.data.Refused}
		for _, o := range s.outcomes {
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
		out = append(out, sum)
	}
	return out
}

func printSummaries(w io.Writer, runs []*sheetRun, sums []SheetSummary, dryRun bool, err error, warning string) {
	if w == nil {
		return
	}
	if dryRun && err == nil {
		_, _ = fmt.Fprintln(w, "Dry run: nothing was written.")
	}
	for i, s := range sums {
		switch {
		case s.Refused != "":
			_, _ = fmt.Fprintf(w, "%s: refused, %s; not imported\n", s.Sheet, s.Refused)
		case len(runs[i].data.Rows) == 0:
			_, _ = fmt.Fprintf(w, "%s: no rows\n", s.Sheet)
		case s.ImportID == "":
			_, _ = fmt.Fprintf(w, "%s: not sent\n", s.Sheet)
		default:
			_, _ = fmt.Fprintf(w, "%s: created %d · incomplete %d · already there %d · to fix %d\n",
				s.Sheet, s.Created, s.Incomplete, s.AlreadyThere, s.ToFix)
		}
	}
	if warning != "" {
		_, _ = fmt.Fprintln(w, warning)
	}
}
