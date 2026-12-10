package query

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"golang.org/x/sync/errgroup"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// CompletenessView is what a company's data misses and what that blocks (GET /data-completeness,
// workbook importer Task 12): per kind of record, how many the company holds and how many are
// incomplete; every field some record misses, across kinds, in the one global order (Fields); the
// import rows waiting in the inbox; the company profile's own gaps. Its parts are in the wire shape.
type CompletenessView struct {
	Kinds []KindCompleteness
	// Fields is in the global order Go owns and the web keeps (preflight m9): blocking fields first, then
	// the most missed, then the kind's order (Kinds), then the counter's order (the domain's gap fields).
	Fields  []FieldCompleteness
	ToFix   []ToFixCompleteness
	Company []completeness.Gap
}

// KindCompleteness is one kind of record: how many the company holds and how many miss a field.
type KindCompleteness struct {
	Kind       completeness.Kind `json:"kind"`
	Total      int64             `json:"total"`
	Incomplete int64             `json:"incomplete"`
}

// FieldCompleteness is one field of a kind some record misses: how many miss it (for a batch field, the
// products with a batch missing it) and what it blocks (none: it is only shown).
type FieldCompleteness struct {
	Kind    completeness.Kind     `json:"kind"`
	Field   string                `json:"field"`
	Records int64                 `json:"records"`
	Blocks  []completeness.Action `json:"blocks"`
}

// ToFixCompleteness is how many rows of an import kind wait in the import inbox, open.
type ToFixCompleteness struct {
	Kind string `json:"kind"`
	Rows int64  `json:"rows"`
}

// CompletenessDeps are the counts each module states about its own records; nobody imports anyone.
type CompletenessDeps struct {
	// Counters are the modules' record counts; the kinds are answered in this order.
	Counters []completeness.Counter
	ToFix    completeness.ToFixCounter
	Company  completeness.CompanyGapReader
}

// CompletenessHandler composes the view.
type CompletenessHandler struct {
	counters []completeness.Counter
	toFix    completeness.ToFixCounter
	company  completeness.CompanyGapReader
}

// NewCompletenessHandler wires the handler.
func NewCompletenessHandler(d CompletenessDeps) CompletenessHandler {
	if len(d.Counters) == 0 || slices.Contains(d.Counters, nil) || d.ToFix == nil || d.Company == nil {
		panic("query: NewCompletenessHandler needs its counters, the inbox count and the company gaps")
	}
	return CompletenessHandler{counters: slices.Clone(d.Counters), toFix: d.ToFix, company: d.Company}
}

type counted struct {
	totals []completeness.Total
	counts []completeness.Count
}

// Handle answers the company's view. Each module's count is one bounded read in its own tenant
// transaction, run concurrently (a bounded fan-out), so the parts can differ by the milliseconds
// the request took. One failing read fails the answer: a partial view would read as complete.
func (h CompletenessHandler) Handle(ctx context.Context, tenantID tenancy.ID) (CompletenessView, error) {
	results := make([]counted, len(h.counters))
	var toFix map[string]int64
	var company []completeness.Gap
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(fanOut)
	for i, c := range h.counters {
		g.Go(func() error {
			totals, counts, err := c.Counts(gctx, tenantID)
			if err != nil {
				return fmt.Errorf("data completeness: counts: %w", err)
			}
			results[i] = counted{totals: totals, counts: counts}
			return nil
		})
	}
	g.Go(func() error {
		var err error
		if toFix, err = h.toFix.ToFix(gctx, tenantID); err != nil {
			return fmt.Errorf("data completeness: to fix: %w", err)
		}
		return nil
	})
	g.Go(func() error {
		var err error
		if company, err = h.company.CompanyGaps(gctx, tenantID); err != nil {
			return fmt.Errorf("data completeness: company: %w", err)
		}
		return nil
	})
	if err := g.Wait(); err != nil {
		return CompletenessView{}, err
	}
	kinds, fields := []KindCompleteness{}, []FieldCompleteness{}
	for _, r := range results {
		k, f, err := kindsOf(r)
		if err != nil {
			return CompletenessView{}, err
		}
		kinds, fields = append(kinds, k...), append(fields, f...)
	}
	return CompletenessView{Kinds: kinds, Fields: inGlobalOrder(fields, kinds), ToFix: toFixOf(toFix), Company: companyOf(company)}, nil
}

// kindsOf is one module's kinds, in its order, and the fields some record misses, in its order.
func kindsOf(r counted) ([]KindCompleteness, []FieldCompleteness, error) {
	kinds := make([]KindCompleteness, 0, len(r.totals))
	known := map[completeness.Kind]bool{}
	for _, t := range r.totals {
		known[t.Kind] = true
		kinds = append(kinds, KindCompleteness{Kind: t.Kind, Total: t.Records, Incomplete: t.Incomplete})
	}
	var fields []FieldCompleteness
	for _, c := range r.counts {
		if !known[c.Kind] {
			return nil, nil, fmt.Errorf("data completeness: a count of kind %q without its total", c.Kind)
		}
		if c.Records > 0 {
			fields = append(fields, FieldCompleteness{Kind: c.Kind, Field: c.Field, Records: c.Records, Blocks: blocksOf(c.Kind, c.Field)})
		}
	}
	return kinds, fields, nil
}

// inGlobalOrder sorts every kind's fields into the one order (preflight m9): blocking first, then the
// most missed, then the kind's place in kinds; a tie keeps the counter's order (the domain's gap fields).
func inGlobalOrder(fields []FieldCompleteness, kinds []KindCompleteness) []FieldCompleteness {
	place := make(map[completeness.Kind]int, len(kinds))
	for i, k := range kinds {
		place[k.Kind] = i
	}
	slices.SortStableFunc(fields, func(a, b FieldCompleteness) int {
		return cmp.Or(blockingFirst(a.Blocks, b.Blocks), cmp.Compare(b.Records, a.Records), cmp.Compare(place[a.Kind], place[b.Kind]))
	})
	return fields
}

// blocksOf is what a missing field blocks, from the one gap table; never nil.
func blocksOf(kind completeness.Kind, field string) []completeness.Action {
	if b := completeness.GapOf(kind, field).Blocks; b != nil {
		return b
	}
	return []completeness.Action{}
}

// blockingFirst orders a field that blocks an action before one that blocks none.
func blockingFirst(a, b []completeness.Action) int {
	switch {
	case len(a) > 0 && len(b) == 0:
		return -1
	case len(a) == 0 && len(b) > 0:
		return 1
	}
	return 0
}

// toFixOf is the open inbox rows per kind, most first (then by kind); a kind with none is absent.
func toFixOf(rows map[string]int64) []ToFixCompleteness {
	out := []ToFixCompleteness{}
	for kind, n := range rows {
		if n > 0 {
			out = append(out, ToFixCompleteness{Kind: kind, Rows: n})
		}
	}
	slices.SortFunc(out, func(a, b ToFixCompleteness) int {
		return cmp.Or(cmp.Compare(b.Rows, a.Rows), cmp.Compare(a.Kind, b.Kind))
	})
	return out
}

// companyOf is the company's gaps, blocking first and otherwise in the domain's order.
func companyOf(gaps []completeness.Gap) []completeness.Gap {
	out := make([]completeness.Gap, 0, len(gaps))
	for _, g := range gaps {
		if g.Blocks == nil {
			g.Blocks = []completeness.Action{}
		}
		out = append(out, g)
	}
	slices.SortStableFunc(out, func(a, b completeness.Gap) int { return blockingFirst(a.Blocks, b.Blocks) })
	return out
}
