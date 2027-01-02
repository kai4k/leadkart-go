package query

import (
	"cmp"
	"slices"
	"time"
)

// B2CLThresholdPaise is Rule 59(4): an unregistered inter-state invoice strictly above it is B2C (large).
const B2CLThresholdPaise int64 = 1_00_000_00

// GSTInvoiceLine is one tax line of an issued invoice.
type GSTInvoiceLine struct {
	InvoiceID, Number                                  string
	Day                                                time.Time
	BuyerGSTIN, BuyerName, PlaceOfSupply, CompanyState string
	InvoiceValuePaise                                  int64
	HSN, UQC                                           string
	Quantity                                           int64
	RateBps                                            int
	TaxablePaise, CGSTPaise, SGSTPaise, IGSTPaise      int64
}

// GSTNoteLine is one line of a credit or cancellation note, with the original document it reverses.
type GSTNoteLine struct {
	NoteID, Number                                     string
	Day                                                time.Time
	OriginalNumber                                     string
	InvoiceDay                                         time.Time
	InvoiceValuePaise                                  int64 // 0 when unknown, which is never above the threshold
	Quantity                                           int64 // returned packs; 0 for a value-only note
	BuyerGSTIN, BuyerName, PlaceOfSupply, CompanyState string
	NoteValuePaise                                     int64
	HSN, UQC                                           string
	RateBps                                            int
	TaxablePaise, CGSTPaise, SGSTPaise, IGSTPaise      int64
	Debit                                              bool // a debit note: its amounts arrive negative
}

// DocSeries is one document series issued in the period.
type DocSeries struct {
	Nature, FY, From, To string
	Total, Cancelled     int64
}

// Gstr1Tax is a taxable value and its tax heads.
type Gstr1Tax struct{ TaxablePaise, CGSTPaise, SGSTPaise, IGSTPaise int64 }

func (t Gstr1Tax) tax() Gstr1Tax { return t }

func (t *Gstr1Tax) add(o Gstr1Tax, sign int64) {
	t.TaxablePaise += sign * o.TaxablePaise
	t.CGSTPaise += sign * o.CGSTPaise
	t.SGSTPaise += sign * o.SGSTPaise
	t.IGSTPaise += sign * o.IGSTPaise
}

// B2BRow is one rate of an invoice to a registered buyer.
type B2BRow struct {
	GSTIN, Name, InvoiceID, Number, PlaceOfSupply string
	Day                                           time.Time
	InvoiceValuePaise                             int64
	RateBps                                       int
	Gstr1Tax
}

// B2CLRow is one rate of a large inter-state invoice to an unregistered buyer.
type B2CLRow struct {
	InvoiceID, Number, PlaceOfSupply string
	Day                              time.Time
	InvoiceValuePaise                int64
	RateBps                          int
	Gstr1Tax
}

// B2CSRow is the net of every other unregistered supply at one place of supply and rate.
type B2CSRow struct {
	PlaceOfSupply string
	InterState    bool
	RateBps       int
	Gstr1Tax
}

// CreditNoteRow is one rate of a note to a registered buyer. A note's amounts are positive.
type CreditNoteRow struct {
	Debit                                                      bool
	GSTIN, Name, NoteID, Number, OriginalNumber, PlaceOfSupply string
	Day, InvoiceDay                                            time.Time
	NoteValuePaise                                             int64
	RateBps                                                    int
	Gstr1Tax
}

// UnregisteredNoteRow is one rate of a note against a B2CL invoice.
type UnregisteredNoteRow struct {
	Debit                                         bool
	NoteID, Number, OriginalNumber, PlaceOfSupply string
	Day, InvoiceDay                               time.Time
	NoteValuePaise                                int64
	RateBps                                       int
	Gstr1Tax
}

// NilRow is the net nil-rated value of one supply type.
type NilRow struct {
	InterState, Registered bool
	NilPaise               int64
}

// HSNRow is one HSN, unit and rate, net of notes.
type HSNRow struct {
	HSN, UQC             string
	RateBps              int
	Quantity, ValuePaise int64
	Gstr1Tax
}

// DocRow is one series of documents issued.
type DocRow struct {
	Nature, From, To      string
	Total, Cancelled, Net int64
}

// SummaryRow is one section's document count and totals.
type SummaryRow struct {
	Section   Gstr1Section
	Documents int64
	Gstr1Tax
}

// Gstr1 is a period's return.
type Gstr1 struct {
	B2B            []B2BRow
	B2CL           []B2CLRow
	B2CS           []B2CSRow
	CDNR           []CreditNoteRow
	CDNUR          []UnregisteredNoteRow
	Nil            []NilRow
	HSNB2B, HSNB2C []HSNRow
	Docs           []DocRow
	Summary        []SummaryRow
}

type (
	docRate struct {
		id   string
		rate int
	}
	posRate struct {
		pos  string
		rate int
	}
	hsnKey struct {
		hsn, uqc string
		rate     int
	}
	nilKey struct{ inter, registered bool }
)

type gstr1Builder struct {
	b2b   map[docRate]*B2BRow
	b2cl  map[docRate]*B2CLRow
	b2cs  map[posRate]*B2CSRow
	cdnr  map[docRate]*CreditNoteRow
	cdnur map[docRate]*UnregisteredNoteRow
	nils  map[nilKey]*NilRow
	hsn   [2]map[hsnKey]*HSNRow // B2B, B2C
	docs  map[Gstr1Section]map[string]bool
}

// buildGstr1 sorts the period's invoice and note lines into the return's sections.
func buildGstr1(invoices []GSTInvoiceLine, notes []GSTNoteLine, series []DocSeries) Gstr1 {
	b := gstr1Builder{
		b2b: map[docRate]*B2BRow{}, b2cl: map[docRate]*B2CLRow{}, b2cs: map[posRate]*B2CSRow{},
		cdnr: map[docRate]*CreditNoteRow{}, cdnur: map[docRate]*UnregisteredNoteRow{}, nils: map[nilKey]*NilRow{},
		hsn:  [2]map[hsnKey]*HSNRow{{}, {}},
		docs: map[Gstr1Section]map[string]bool{},
	}
	for _, l := range invoices {
		b.invoice(l)
	}
	for _, l := range notes {
		b.note(l)
	}
	g := b.rows()
	g.Docs = docRows(series)
	g.Summary = b.summary(g)
	return g
}

func (b *gstr1Builder) invoice(l GSTInvoiceLine) {
	tax := Gstr1Tax{l.TaxablePaise, l.CGSTPaise, l.SGSTPaise, l.IGSTPaise}
	registered, inter := l.BuyerGSTIN != "", l.PlaceOfSupply != l.CompanyState
	b.addHSN(registered, hsnKey{l.HSN, l.UQC, l.RateBps}, l.InvoiceID, l.Quantity, tax, 1)
	k := docRate{l.InvoiceID, l.RateBps}
	switch {
	case l.RateBps == 0:
		b.addNil(nilKey{inter, registered}, l.InvoiceID, tax.TaxablePaise)
	case registered:
		at(b.b2b, k, B2BRow{
			GSTIN: l.BuyerGSTIN, Name: l.BuyerName, InvoiceID: l.InvoiceID, Number: l.Number, PlaceOfSupply: l.PlaceOfSupply,
			Day: l.Day, InvoiceValuePaise: l.InvoiceValuePaise, RateBps: l.RateBps,
		}).add(tax, 1)
		b.count(SectionB2B, l.InvoiceID)
	case inter && l.InvoiceValuePaise > B2CLThresholdPaise:
		at(b.b2cl, k, B2CLRow{
			InvoiceID: l.InvoiceID, Number: l.Number, PlaceOfSupply: l.PlaceOfSupply,
			Day: l.Day, InvoiceValuePaise: l.InvoiceValuePaise, RateBps: l.RateBps,
		}).add(tax, 1)
		b.count(SectionB2CL, l.InvoiceID)
	default:
		b.addB2CS(l.PlaceOfSupply, inter, l.RateBps, l.InvoiceID, tax, 1)
	}
}

// note follows its original document's class; only a B2CS or nil-rated note nets into a net section.
func (b *gstr1Builder) note(l GSTNoteLine) {
	tax := Gstr1Tax{l.TaxablePaise, l.CGSTPaise, l.SGSTPaise, l.IGSTPaise}
	registered, inter := l.BuyerGSTIN != "", l.PlaceOfSupply != l.CompanyState
	b.addHSN(registered, hsnKey{l.HSN, l.UQC, l.RateBps}, l.NoteID, l.Quantity, tax, -1)
	k := docRate{l.NoteID, l.RateBps}
	// table 9B states a debit note's amounts positive, under its own note type
	row := tax
	if l.Debit {
		row = Gstr1Tax{-tax.TaxablePaise, -tax.CGSTPaise, -tax.SGSTPaise, -tax.IGSTPaise}
		l.NoteValuePaise = -l.NoteValuePaise
	}
	switch {
	case l.RateBps == 0:
		b.addNil(nilKey{inter, registered}, l.NoteID, -tax.TaxablePaise)
	case registered:
		at(b.cdnr, k, CreditNoteRow{
			Debit: l.Debit, GSTIN: l.BuyerGSTIN, Name: l.BuyerName, NoteID: l.NoteID, Number: l.Number, OriginalNumber: l.OriginalNumber,
			PlaceOfSupply: l.PlaceOfSupply, Day: l.Day, InvoiceDay: l.InvoiceDay,
			NoteValuePaise: l.NoteValuePaise, RateBps: l.RateBps,
		}).add(row, 1)
		b.count(SectionCDNR, l.NoteID)
	case inter && l.InvoiceValuePaise > B2CLThresholdPaise:
		at(b.cdnur, k, UnregisteredNoteRow{
			Debit: l.Debit, NoteID: l.NoteID, Number: l.Number, OriginalNumber: l.OriginalNumber, PlaceOfSupply: l.PlaceOfSupply,
			Day: l.Day, InvoiceDay: l.InvoiceDay, NoteValuePaise: l.NoteValuePaise, RateBps: l.RateBps,
		}).add(row, 1)
		b.count(SectionCDNUR, l.NoteID)
	default:
		b.addB2CS(l.PlaceOfSupply, inter, l.RateBps, l.NoteID, tax, -1)
	}
}

func (b *gstr1Builder) addB2CS(pos string, inter bool, rate int, doc string, tax Gstr1Tax, sign int64) {
	at(b.b2cs, posRate{pos, rate}, B2CSRow{PlaceOfSupply: pos, InterState: inter, RateBps: rate}).add(tax, sign)
	b.count(SectionB2CS, doc)
}

func (b *gstr1Builder) addNil(k nilKey, doc string, paise int64) {
	at(b.nils, k, NilRow{InterState: k.inter, Registered: k.registered}).NilPaise += paise
	b.count(SectionNil, doc)
}

func (b *gstr1Builder) addHSN(registered bool, k hsnKey, doc string, qty int64, tax Gstr1Tax, sign int64) {
	i, section := 1, SectionHSNB2C
	if registered {
		i, section = 0, SectionHSNB2B
	}
	r := at(b.hsn[i], k, HSNRow{HSN: k.hsn, UQC: k.uqc, RateBps: k.rate})
	r.Quantity += sign * qty
	r.add(tax, sign)
	r.ValuePaise += sign * (tax.TaxablePaise + tax.CGSTPaise + tax.SGSTPaise + tax.IGSTPaise)
	b.count(section, doc)
}

func (b *gstr1Builder) count(s Gstr1Section, doc string) {
	if b.docs[s] == nil {
		b.docs[s] = map[string]bool{}
	}
	b.docs[s][doc] = true
}

func (b *gstr1Builder) rows() Gstr1 {
	byHSN := func(x, y HSNRow) int {
		return cmp.Or(cmp.Compare(x.HSN, y.HSN), cmp.Compare(x.UQC, y.UQC), cmp.Compare(x.RateBps, y.RateBps))
	}
	return Gstr1{
		B2B: sorted(b.b2b, func(x, y B2BRow) int {
			return cmp.Or(x.Day.Compare(y.Day), cmp.Compare(x.Number, y.Number), cmp.Compare(x.RateBps, y.RateBps), cmp.Compare(x.InvoiceID, y.InvoiceID))
		}),
		B2CL: sorted(b.b2cl, func(x, y B2CLRow) int {
			return cmp.Or(x.Day.Compare(y.Day), cmp.Compare(x.Number, y.Number), cmp.Compare(x.RateBps, y.RateBps), cmp.Compare(x.InvoiceID, y.InvoiceID))
		}),
		B2CS: sorted(b.b2cs, func(x, y B2CSRow) int {
			return cmp.Or(cmp.Compare(x.PlaceOfSupply, y.PlaceOfSupply), cmp.Compare(x.RateBps, y.RateBps))
		}),
		CDNR: sorted(b.cdnr, func(x, y CreditNoteRow) int {
			return cmp.Or(x.Day.Compare(y.Day), cmp.Compare(x.Number, y.Number), cmp.Compare(x.RateBps, y.RateBps), cmp.Compare(x.NoteID, y.NoteID))
		}),
		CDNUR: sorted(b.cdnur, func(x, y UnregisteredNoteRow) int {
			return cmp.Or(x.Day.Compare(y.Day), cmp.Compare(x.Number, y.Number), cmp.Compare(x.RateBps, y.RateBps), cmp.Compare(x.NoteID, y.NoteID))
		}),
		// The portal's order: INTRB2B, INTRAB2B, INTRB2C, INTRAB2C.
		Nil: sorted(b.nils, func(x, y NilRow) int {
			return cmp.Or(trueFirst(x.Registered, y.Registered), trueFirst(x.InterState, y.InterState))
		}),
		HSNB2B: sorted(b.hsn[0], byHSN),
		HSNB2C: sorted(b.hsn[1], byHSN),
	}
}

func (b *gstr1Builder) summary(g Gstr1) []SummaryRow {
	totals := map[Gstr1Section]Gstr1Tax{
		SectionB2B: totalOf(g.B2B), SectionB2CL: totalOf(g.B2CL), SectionB2CS: totalOf(g.B2CS),
		SectionCDNR:   netOfDebits(g.CDNR, func(r CreditNoteRow) bool { return r.Debit }),
		SectionCDNUR:  netOfDebits(g.CDNUR, func(r UnregisteredNoteRow) bool { return r.Debit }),
		SectionHSNB2B: totalOf(g.HSNB2B), SectionHSNB2C: totalOf(g.HSNB2C),
	}
	for _, r := range g.Nil {
		t := totals[SectionNil]
		t.TaxablePaise += r.NilPaise
		totals[SectionNil] = t
	}
	var out []SummaryRow
	for _, s := range gstr1Sections()[1:] {
		row := SummaryRow{Section: s, Documents: int64(len(b.docs[s])), Gstr1Tax: totals[s]}
		if s == SectionDocs {
			for _, r := range g.Docs {
				row.Documents += r.Total
			}
		}
		out = append(out, row)
	}
	return out
}

func totalOf[R interface{ tax() Gstr1Tax }](rows []R) Gstr1Tax {
	var t Gstr1Tax
	for _, r := range rows {
		t.add(r.tax(), 1)
	}
	return t
}

// netOfDebits is table 9B's total: credit notes less debit notes.
func netOfDebits[R interface{ tax() Gstr1Tax }](rows []R, debit func(R) bool) Gstr1Tax {
	var t Gstr1Tax
	for _, r := range rows {
		sign := int64(1)
		if debit(r) {
			sign = -1
		}
		t.add(r.tax(), sign)
	}
	return t
}

// docRows lists invoice series before credit note series. A LeadKart invoice is never cancelled.
func docRows(series []DocSeries) []DocRow {
	s := slices.Clone(series)
	slices.SortFunc(s, func(x, y DocSeries) int {
		return cmp.Or(cmp.Compare(y.Nature, x.Nature), cmp.Compare(x.FY, y.FY), cmp.Compare(x.From, y.From))
	})
	var out []DocRow
	for _, d := range s {
		out = append(out, DocRow{Nature: d.Nature, From: d.From, To: d.To, Total: d.Total, Cancelled: d.Cancelled, Net: d.Total - d.Cancelled})
	}
	return out
}

// at is the row under k, seeded on first use.
func at[K comparable, R any](m map[K]*R, k K, seed R) *R {
	r := m[k]
	if r == nil {
		r = &seed
		m[k] = r
	}
	return r
}

func sorted[K comparable, R any](m map[K]*R, order func(x, y R) int) []R {
	var out []R
	for _, r := range m {
		out = append(out, *r)
	}
	slices.SortFunc(out, order)
	return out
}

func trueFirst(x, y bool) int {
	switch {
	case x == y:
		return 0
	case x:
		return -1
	}
	return 1
}
