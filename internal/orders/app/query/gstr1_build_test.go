package query_test

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"gopkg.in/yaml.v3"

	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

type gstr1Case struct {
	Name     string                 `json:"name"`
	Invoices []query.GSTInvoiceLine `json:"invoices"`
	Notes    []query.GSTNoteLine    `json:"notes"`
	Series   []query.DocSeries      `json:"series"`
	Want     query.Gstr1            `json:"want"`
	Gstr3b   *query.Gstr3bOutward   `json:"gstr3b"`
}

func gstr1Cases(t *testing.T) []gstr1Case {
	t.Helper()
	raw, err := os.ReadFile("testdata/gstr1_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []gstr1Case
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	return cases
}

func TestBuildGstr1_SharedCases(t *testing.T) {
	t.Parallel()
	for _, c := range gstr1Cases(t) {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			got := query.BuildGstr1(c.Invoices, c.Notes, c.Series)
			if c.Want.Summary == nil { // one case states the summary; the rest state their sections
				got.Summary = nil
			}
			if diff := cmp.Diff(c.Want, got); diff != "" {
				t.Errorf("(-want +got):\n%s", diff)
			}
		})
	}
}

func TestBuildGstr3bOutward_SharedCases(t *testing.T) {
	t.Parallel()
	for _, c := range gstr1Cases(t) {
		if c.Gstr3b == nil {
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			got := query.BuildGstr1(c.Invoices, c.Notes, c.Series).Outward3B()
			if diff := cmp.Diff(*c.Gstr3b, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("(-want +got):\n%s", diff)
			}
		})
	}
}

func TestBuildGstr1_IsDeterministic(t *testing.T) {
	t.Parallel()
	var invoices []query.GSTInvoiceLine
	var notes []query.GSTNoteLine
	var series []query.DocSeries
	for _, c := range gstr1Cases(t) {
		for _, l := range c.Invoices {
			l.InvoiceID = c.Name + l.InvoiceID // the cases reuse ids
			invoices = append(invoices, l)
		}
		for _, l := range c.Notes {
			l.NoteID = c.Name + l.NoteID
			notes = append(notes, l)
		}
		series = append(series, c.Series...)
	}
	want := query.BuildGstr1(invoices, notes, series)
	for range max(len(invoices), len(notes), len(series)) {
		invoices, notes, series = reordered(invoices), reordered(notes), reordered(series)
		if diff := cmp.Diff(want, query.BuildGstr1(invoices, notes, series)); diff != "" {
			t.Fatalf("reordered input changed the return:\n%s", diff)
		}
	}
}

// reordered reverses all but the first element, so repeating it visits many input orders.
func reordered[T any](s []T) []T {
	out := slices.Clone(s)
	if len(out) > 1 {
		slices.Reverse(out[1:])
		out = append(out[1:], out[0])
	}
	return out
}

// The web's types are generated from the spec's enum, so the constants must be that list in that order.
func TestGstr1Sections_MatchTheSpecEnum(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Components struct {
			Schemas map[string]yaml.Node `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	node := spec.Components.Schemas["Gstr1Section"]
	var section struct {
		Enum []query.Gstr1Section `yaml:"enum"`
	}
	if err := node.Decode(&section); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(section.Enum, query.Gstr1SectionList()); diff != "" {
		t.Errorf("(-spec +go):\n%s", diff)
	}
}

// 3.1(a) is GSTR-1's taxable supplies net of its credit notes; 3.1(c) is its nil-rated table.
func TestGstr3b_OutwardMatchesGstr1(t *testing.T) {
	t.Parallel()
	for _, c := range gstr1Cases(t) {
		g := query.BuildGstr1(c.Invoices, c.Notes, c.Series)
		var taxed, nilRated int64
		for _, r := range g.B2B {
			taxed += r.TaxablePaise
		}
		for _, r := range g.B2CL {
			taxed += r.TaxablePaise
		}
		for _, r := range g.B2CS {
			taxed += r.TaxablePaise
		}
		for _, r := range g.CDNR {
			taxed -= r.TaxablePaise
		}
		for _, r := range g.CDNUR {
			taxed -= r.TaxablePaise
		}
		for _, r := range g.Nil {
			nilRated += r.NilPaise
		}
		got := g.Outward3B().Rows31
		if got[0].TaxablePaise != taxed || got[2].TaxablePaise != nilRated {
			t.Errorf("%s: (a) %d want %d, (c) %d want %d", c.Name, got[0].TaxablePaise, taxed, got[2].TaxablePaise, nilRated)
		}
	}
}

func TestGstr3b_InterStateUnregisteredByState(t *testing.T) {
	t.Parallel()
	tax := func(taxable int64) query.Gstr1Tax {
		return query.Gstr1Tax{TaxablePaise: taxable, IGSTPaise: taxable / 10}
	}
	g := query.Gstr1{
		B2B:   []query.B2BRow{{PlaceOfSupply: "27", Gstr1Tax: tax(900)}},
		B2CL:  []query.B2CLRow{{PlaceOfSupply: "29", Gstr1Tax: tax(500)}},
		B2CS:  []query.B2CSRow{{PlaceOfSupply: "27", InterState: true, Gstr1Tax: tax(200)}, {PlaceOfSupply: "07", Gstr1Tax: tax(100)}},
		CDNUR: []query.UnregisteredNoteRow{{PlaceOfSupply: "29", Gstr1Tax: tax(100)}},
	}
	want := []query.Row32{{PlaceOfSupply: "27", TaxablePaise: 200, IGSTPaise: 20}, {PlaceOfSupply: "29", TaxablePaise: 400, IGSTPaise: 40}}
	if diff := cmp.Diff(want, g.Outward3B().Rows32); diff != "" {
		t.Errorf("(-want +got):\n%s", diff)
	}
}
