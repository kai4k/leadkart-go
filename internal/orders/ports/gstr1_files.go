// gstr1_files.go — GSTR-1's files: the portal JSON, the offline tool's CSVs and a readable workbook.
//
// The JSON keys and the CSV headers follow the offline tool as documented by third parties: GSTN publishes
// no schema. Importing each file into the offline tool is the release check.

package ports

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/csvsafe"
	"github.com/leadkart/leadkart-go/internal/common/gststate"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

const (
	gstr1ExportRoute = "POST /api/v1/orders/reports/gstr-1-returns/export"
	gstr1ExportName  = "GSTR-1"
	// gstr1Version and gstr1Hash are what files made for the offline tool carry.
	gstr1Version = "GST3.2.4"
	gstr1Hash    = "hash"

	// portalDateLayout and offlineDateLayout are the dates of the JSON and of the CSV templates.
	portalDateLayout  = "02-01-2006"
	offlineDateLayout = "02-Jan-2006"

	natureInvoices   = "Invoices for outward supply"
	natureDebitNotes = "Debit Note"
)

var gstr1Formats = []tablehttp.Format{tablehttp.FormatJSON, tablehttp.FormatCSV, tablehttp.FormatXLSX}

// handleGstr1Export records an ask for one file; the export job builds it (ADR 0094). The GSTIN and size
// checks run here, so a return that cannot be filed is refused and not queued.
func handleGstr1Export(log *slog.Logger, a app.Application, exporter *tablehttp.Exporter, requests tablehttp.Requester) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		params := tablehttp.AuditFilters(q, []string{"from", "to", "section"}, nil)
		note := func(ctx context.Context, o tablehttp.Outcome) {
			authn.NoteExport(ctx, authn.ExportRecord{Format: string(o.Format), Rows: o.Rows, Params: params})
		}
		format, _ := tablehttp.ParseFormat(q.Get("format"), gstr1Formats...)
		refused := func() { note(r.Context(), tablehttp.Outcome{Format: format, Refused: true}) }

		section, known := query.ParseGstr1Section(q.Get("section"))
		if !known && q.Get("section") != "" {
			refused()
			httpanswer.WriteFieldErrors(w, http.StatusBadRequest, errCodeInvalidFilter, map[string][]string{"section": {"not_allowed"}})
			return
		}
		if format == tablehttp.FormatCSV && (!known || section == query.SectionSummary) {
			refused()
			httpanswer.WriteProblem(w, http.StatusBadRequest, tablehttp.CodeInvalidFormat, "a CSV file holds one section: name it in section")
			return
		}
		ask, ok := gstReturnRequest(w, r, log, a)
		if !ok {
			refused()
			return
		}
		exporter.Accept(w, r, requests, tablehttp.AcceptSpec{
			Route: gstr1ExportRoute, Name: gstr1ExportName, Formats: gstr1Formats, Note: note,
			Probe: func(ctx context.Context, _ int) (int, error) {
				view, err := a.Queries.Gstr1.Handle(ctx, ask)
				if err != nil {
					return 0, gstProbeError(err)
				}
				// only the workbook has a row cap below the source cap the query already holds
				if format != tablehttp.FormatXLSX {
					return 0, nil
				}
				rows := 0
				for _, s := range gstr1Sheets(view.Return) {
					rows += len(s.Rows)
				}
				return rows, nil
			},
		})
	})
}

// gstProbeError is what stops a return's file from being queued.
func gstProbeError(err error) error {
	if errors.Is(err, query.ErrGSTSourceTooLarge) {
		return &tablehttp.Refusal{
			Status: http.StatusUnprocessableEntity, Code: tablehttp.CodeExportTooLarge,
			Message: "too many lines for one return; ask for a shorter period", MaxRows: reportperiod.MaxGSTSourceRows,
		}
	}
	return exportRefusal(err)
}

// ReturnBuilders are the builders of the GST returns' files. A return is company wide, so unlike
// [ExportBuilders] no lead scope is re-checked.
func ReturnBuilders(exporter *tablehttp.Exporter, a app.Application) []tablehttp.Builder {
	p := permission.IdentityPermissions.Reports.GST
	return []tablehttp.Builder{{
		Name: gstr1ExportName, Route: gstr1ExportRoute, Permissions: []string{p.Export, p.View},
		Build: func(ctx context.Context, format tablehttp.Format, q url.Values, w io.Writer) (tablehttp.Built, error) {
			return buildGstr1File(ctx, exporter, a, format, q, w)
		},
	}, {
		Name: gstr3bExportName, Route: gstr3bExportRoute, Permissions: []string{p.Export, p.View},
		Build: func(ctx context.Context, format tablehttp.Format, q url.Values, w io.Writer) (tablehttp.Built, error) {
			return buildGstr3bFile(ctx, exporter, a, format, q, w)
		},
	}}
}

func buildGstr1File(ctx context.Context, exporter *tablehttp.Exporter, a app.Application, format tablehttp.Format, q url.Values, w io.Writer) (tablehttp.Built, error) {
	var none tablehttp.Built
	tid, _, ok := authn.ExportCaller(ctx)
	period, refusal := tablehttp.ParsePeriod(q)
	section, known := query.ParseGstr1Section(q.Get("section"))
	if !ok || refusal != nil || (format == tablehttp.FormatCSV && !known) {
		return none, errors.New("gstr-1: the ask has no caller, period or section")
	}
	at, err := query.PeriodOf(ctx, tid, period, a.Queries.GetPolicy)
	if err != nil {
		return none, fmt.Errorf("gstr-1: period: %w", err)
	}
	view, err := a.Queries.Gstr1.Handle(ctx, query.Gstr1Query{TenantID: tid, Period: at})
	if err != nil {
		return none, fmt.Errorf("gstr-1: %w", err)
	}
	name := "gstr1-" + view.FP
	var rows int
	switch format {
	case tablehttp.FormatXLSX:
		rows, err = exporter.WriteBook(ctx, w, func(context.Context, int) ([]tablehttp.BookSheet, error) {
			return gstr1Sheets(view.Return), nil
		})
	case tablehttp.FormatCSV:
		name += "-" + gstr1FileSection(section)
		rows, err = writeGstr1CSV(w, section, view.Return)
	default:
		rows, err = writeGstr1JSON(w, view)
	}
	if err != nil {
		return none, fmt.Errorf("gstr-1: write: %w", err)
	}
	return tablehttp.Built{FileName: name + "." + string(format), ContentType: tablehttp.ContentType(format), Rows: rows}, nil
}

// gstr1FileSection is the section's part of a CSV file's name: the offline tool calls the nil sheet exemp.
func gstr1FileSection(s query.Gstr1Section) string {
	if s == query.SectionNil {
		return "exemp"
	}
	return string(s)
}

// gstr1SheetOrder is the workbook's sheets.
var gstr1SheetOrder = []query.Gstr1Section{
	query.SectionSummary, query.SectionB2B, query.SectionB2CL, query.SectionB2CS, query.SectionCDNR,
	query.SectionCDNUR, query.SectionNil, query.SectionHSNB2B, query.SectionHSNB2C, query.SectionDocs,
}

func gstr1Sheets(g query.Gstr1) []tablehttp.BookSheet {
	out := make([]tablehttp.BookSheet, len(gstr1SheetOrder))
	for i, s := range gstr1SheetOrder {
		out[i] = gstr1Sheet(s, g)
	}
	return out
}

// gstr1Sheet is a section under the screen's columns.
func gstr1Sheet(section query.Gstr1Section, g query.Gstr1) tablehttp.BookSheet {
	name := gstr1FileSection(section)
	switch section {
	case query.SectionB2B:
		return bookSheet(name, b2bColumns(), g.B2B)
	case query.SectionB2CL:
		return bookSheet(name, b2clColumns(), g.B2CL)
	case query.SectionB2CS:
		return bookSheet(name, b2csColumns(), g.B2CS)
	case query.SectionCDNR:
		return bookSheet(name, cdnrColumns(), g.CDNR)
	case query.SectionCDNUR:
		return bookSheet(name, cdnurColumns(), g.CDNUR)
	case query.SectionNil:
		return bookSheet(name, nilColumns(), allNilRows(g.Nil))
	case query.SectionHSNB2B:
		return bookSheet(name, hsnColumns(), g.HSNB2B)
	case query.SectionHSNB2C:
		return bookSheet(name, hsnColumns(), g.HSNB2C)
	case query.SectionDocs:
		return bookSheet(name, docColumns(), g.Docs)
	case query.SectionSummary:
	}
	return bookSheet(name, summaryColumns(), g.Summary)
}

func bookSheet[T any](name string, cols []tablehttp.Column[T], rows []T) tablehttp.BookSheet { // arch-test:bare-any-generic — T is a section's row; it is only handed to the columns.
	out := tablehttp.BookSheet{Name: name, Columns: make([]tablehttp.ColumnMeta, len(cols)), Rows: make([][]tablehttp.Cell, len(rows))}
	for i, c := range cols {
		out.Columns[i], out.Totals = c.ColumnMeta, out.Totals || c.Total
	}
	for i, row := range rows {
		out.Rows[i] = make([]tablehttp.Cell, len(cols))
		for j, c := range cols {
			out.Rows[i][j] = c.Value(row)
		}
	}
	return out
}

// allNilRows is table 8's four supply types in its order, zero where the period has none.
func allNilRows(rows []query.NilRow) []query.NilRow {
	out := []query.NilRow{{InterState: true, Registered: true}, {Registered: true}, {InterState: true}, {}}
	for i := range out {
		for _, r := range rows {
			if r.InterState == out[i].InterState && r.Registered == out[i].Registered {
				out[i].NilPaise += r.NilPaise
			}
		}
	}
	return out
}

// writeGstr1CSV writes a section as the offline tool's import template: no byte-order mark, its date and
// place of supply forms, and every text cell neutralised against formula injection.
func writeGstr1CSV(w io.Writer, section query.Gstr1Section, g query.Gstr1) (int, error) {
	sheet := gstr1Sheet(section, g)
	hsn := section == query.SectionHSNB2B || section == query.SectionHSNB2C
	// record lays one line out as the template does: it has no net-issued column, and an HSN description
	// (left blank: LeadKart keeps none per code) after the code.
	record := func(value func(i int) string) []string {
		var out []string
		for i, c := range sheet.Columns {
			if section == query.SectionDocs && c.Key == "net" {
				continue
			}
			out = append(out, value(i))
			if hsn && c.Key == "hsn" {
				out = append(out, "")
			}
		}
		return out
	}
	header := record(func(i int) string { return sheet.Columns[i].Label })
	if hsn {
		header[1] = "Description"
	}
	cw := csv.NewWriter(w)
	if err := cw.Write(header); err != nil {
		return 0, fmt.Errorf("gstr-1 header: %w", err)
	}
	for n, row := range sheet.Rows {
		err := cw.Write(record(func(i int) string { return offlineCell(sheet.Columns[i], row[i]) }))
		if err != nil {
			return n, fmt.Errorf("gstr-1 row: %w", err)
		}
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		return len(sheet.Rows), fmt.Errorf("gstr-1 flush: %w", err)
	}
	return len(sheet.Rows), nil
}

// offlineCell is a cell as the offline tool reads it.
func offlineCell(c tablehttp.ColumnMeta, cell tablehttp.Cell) string {
	v := cell.CSV()
	switch {
	case c.Kind == tablehttp.KindDate:
		if d, err := time.Parse(time.DateOnly, v); err == nil {
			return d.Format(offlineDateLayout)
		}
	case c.Key == "place_of_supply":
		if state, err := gststate.ByCode(v); err == nil {
			return state.GSTCode + "-" + state.Name
		}
	}
	// only a text can open a formula: a negative amount stays a number
	if c.Kind == tablehttp.KindText {
		return csvsafe.Cell(v)
	}
	return v
}

// gstAmount is paise written as a JSON number of rupees with two decimals, never through a float.
type gstAmount int64

// MarshalJSON implements json.Marshaler.
func (a gstAmount) MarshalJSON() ([]byte, error) {
	return []byte(tablehttp.Money(int64(a)).CSV()), nil
}

// gstRate is a rate in basis points as a JSON number of percent.
func gstRate(bps int) json.Number { return json.Number(tablehttp.Rate(bps).CSV()) }

type gstTaxJSON struct {
	Rate    json.Number `json:"rt"`
	Taxable gstAmount   `json:"txval"`
	IGST    gstAmount   `json:"iamt"`
	CGST    gstAmount   `json:"camt"`
	SGST    gstAmount   `json:"samt"`
	Cess    gstAmount   `json:"csamt"`
}

func gstTax(bps int, t query.Gstr1Tax) gstTaxJSON {
	return gstTaxJSON{Rate: gstRate(bps), Taxable: gstAmount(t.TaxablePaise), IGST: gstAmount(t.IGSTPaise), CGST: gstAmount(t.CGSTPaise), SGST: gstAmount(t.SGSTPaise)}
}

type gstItemJSON struct {
	Num    int        `json:"num"`
	Detail gstTaxJSON `json:"itm_det"`
}

type gstInvoiceJSON struct {
	Number        string        `json:"inum"`
	Date          string        `json:"idt"`
	Value         gstAmount     `json:"val"`
	PlaceOfSupply string        `json:"pos,omitzero"`
	ReverseCharge string        `json:"rchrg,omitzero"`
	InvoiceType   string        `json:"inv_typ,omitzero"`
	Items         []gstItemJSON `json:"itms"`
}

type gstNoteJSON struct {
	Type          string        `json:"typ,omitzero"`
	NoteType      string        `json:"ntty"`
	Number        string        `json:"nt_num"`
	Date          string        `json:"nt_dt"`
	Value         gstAmount     `json:"val"`
	PlaceOfSupply string        `json:"pos"`
	ReverseCharge string        `json:"rchrg,omitzero"`
	InvoiceType   string        `json:"inv_typ,omitzero"`
	Items         []gstItemJSON `json:"itms"`
}

type gstB2BJSON struct {
	GSTIN    string            `json:"ctin"`
	Invoices []*gstInvoiceJSON `json:"inv"`
}

type gstB2CLJSON struct {
	PlaceOfSupply string            `json:"pos"`
	Invoices      []*gstInvoiceJSON `json:"inv"`
}

type gstB2CSJSON struct {
	SupplyType    string `json:"sply_ty"`
	PlaceOfSupply string `json:"pos"`
	Type          string `json:"typ"`
	gstTaxJSON
}

type gstCDNRJSON struct {
	GSTIN string         `json:"ctin"`
	Notes []*gstNoteJSON `json:"nt"`
}

type gstNilJSON struct {
	SupplyType string    `json:"sply_ty"`
	Nil        gstAmount `json:"nil_amt"`
	Exempt     gstAmount `json:"expt_amt"`
	NonGST     gstAmount `json:"ngsup_amt"`
}

type gstHSNJSON struct {
	Num      int    `json:"num"`
	HSN      string `json:"hsn_sc"`
	UQC      string `json:"uqc"`
	Quantity int64  `json:"qty"`
	gstTaxJSON
}

type gstDocJSON struct {
	Num       int    `json:"num"`
	From      string `json:"from"`
	To        string `json:"to"`
	Total     int64  `json:"totnum"`
	Cancelled int64  `json:"cancel"`
	Net       int64  `json:"net_issue"`
}

type gstDocDetailJSON struct {
	Num  int          `json:"doc_num"`
	Type string       `json:"doc_typ"`
	Docs []gstDocJSON `json:"docs"`
}

type gstNilSectionJSON struct {
	Supplies []gstNilJSON `json:"inv"`
}

type gstHSNSectionJSON struct {
	B2B []gstHSNJSON `json:"hsn_b2b,omitzero"`
	B2C []gstHSNJSON `json:"hsn_b2c,omitzero"`
}

type gstDocSectionJSON struct {
	Details []*gstDocDetailJSON `json:"doc_det"`
}

// gstr1JSON is the portal file. An empty section is left out.
type gstr1JSON struct {
	GSTIN   string             `json:"gstin"`
	FP      string             `json:"fp"`
	Version string             `json:"version"`
	Hash    string             `json:"hash"`
	B2B     []*gstB2BJSON      `json:"b2b,omitzero"`
	B2CL    []*gstB2CLJSON     `json:"b2cl,omitzero"`
	B2CS    []gstB2CSJSON      `json:"b2cs,omitzero"`
	CDNR    []*gstCDNRJSON     `json:"cdnr,omitzero"`
	CDNUR   []*gstNoteJSON     `json:"cdnur,omitzero"`
	Nil     *gstNilSectionJSON `json:"nil,omitzero"`
	HSN     *gstHSNSectionJSON `json:"hsn,omitzero"`
	Docs    *gstDocSectionJSON `json:"doc_issue,omitzero"`
}

// keyed answers the entry of list made for key, appending make's when there is none yet.
func keyed[T any](index map[string]*T, list *[]*T, key string, make func() *T) *T { // arch-test:bare-any-generic — T is one of the file's node types; it is only stored.
	v, ok := index[key]
	if !ok {
		v = make()
		index[key], *list = v, append(*list, v)
	}
	return v
}

func addItem(items *[]gstItemJSON, bps int, t query.Gstr1Tax) {
	*items = append(*items, gstItemJSON{Num: len(*items) + 1, Detail: gstTax(bps, t)})
}

func gstr1Portal(v query.Gstr1View) gstr1JSON {
	g := v.Return
	out := gstr1JSON{GSTIN: v.GSTIN, FP: v.FP, Version: gstr1Version, Hash: gstr1Hash}
	addInvoices(&out, g)
	addNotes(&out, g)
	for _, r := range g.B2CS {
		supply := "INTRA"
		if r.InterState {
			supply = "INTER"
		}
		out.B2CS = append(out.B2CS, gstB2CSJSON{SupplyType: supply, PlaceOfSupply: r.PlaceOfSupply, Type: "OE", gstTaxJSON: gstTax(r.RateBps, r.Gstr1Tax)})
	}
	if len(g.Nil) > 0 {
		out.Nil = &gstNilSectionJSON{}
		for _, r := range allNilRows(g.Nil) {
			supply := "INTRA"
			if r.InterState {
				supply = "INTR"
			}
			whom := "B2C"
			if r.Registered {
				whom = "B2B"
			}
			out.Nil.Supplies = append(out.Nil.Supplies, gstNilJSON{SupplyType: supply + whom, Nil: gstAmount(r.NilPaise)})
		}
	}
	if len(g.HSNB2B)+len(g.HSNB2C) > 0 {
		out.HSN = &gstHSNSectionJSON{B2B: gstHSN(g.HSNB2B), B2C: gstHSN(g.HSNB2C)}
	}
	out.Docs = gstDocs(g.Docs)
	return out
}

// addInvoices nests the invoice rows: a row is one rate of one invoice.
func addInvoices(out *gstr1JSON, g query.Gstr1) {
	parties, invoices := map[string]*gstB2BJSON{}, map[string]*gstInvoiceJSON{}
	for _, r := range g.B2B {
		party := keyed(parties, &out.B2B, r.GSTIN, func() *gstB2BJSON { return &gstB2BJSON{GSTIN: r.GSTIN} })
		inv := keyed(invoices, &party.Invoices, r.InvoiceID, func() *gstInvoiceJSON {
			return &gstInvoiceJSON{Number: r.Number, Date: r.Day.Format(portalDateLayout), Value: gstAmount(r.InvoiceValuePaise),
				PlaceOfSupply: r.PlaceOfSupply, ReverseCharge: "N", InvoiceType: "R"}
		})
		addItem(&inv.Items, r.RateBps, r.Gstr1Tax)
	}
	places := map[string]*gstB2CLJSON{}
	for _, r := range g.B2CL {
		place := keyed(places, &out.B2CL, r.PlaceOfSupply, func() *gstB2CLJSON { return &gstB2CLJSON{PlaceOfSupply: r.PlaceOfSupply} })
		inv := keyed(invoices, &place.Invoices, r.InvoiceID, func() *gstInvoiceJSON {
			return &gstInvoiceJSON{Number: r.Number, Date: r.Day.Format(portalDateLayout), Value: gstAmount(r.InvoiceValuePaise)}
		})
		addItem(&inv.Items, r.RateBps, r.Gstr1Tax)
	}
}

// addNotes nests the credit note rows: a row is one rate of one note.
func addNotes(out *gstr1JSON, g query.Gstr1) {
	parties, notes := map[string]*gstCDNRJSON{}, map[string]*gstNoteJSON{}
	for _, r := range g.CDNR {
		party := keyed(parties, &out.CDNR, r.GSTIN, func() *gstCDNRJSON { return &gstCDNRJSON{GSTIN: r.GSTIN} })
		note := keyed(notes, &party.Notes, r.NoteID, func() *gstNoteJSON {
			return &gstNoteJSON{NoteType: noteType(r.Debit), Number: r.Number, Date: r.Day.Format(portalDateLayout), Value: gstAmount(r.NoteValuePaise),
				PlaceOfSupply: r.PlaceOfSupply, ReverseCharge: "N", InvoiceType: "R"}
		})
		addItem(&note.Items, r.RateBps, r.Gstr1Tax)
	}
	for _, r := range g.CDNUR {
		note := keyed(notes, &out.CDNUR, r.NoteID, func() *gstNoteJSON {
			return &gstNoteJSON{Type: "B2CL", NoteType: noteType(r.Debit), Number: r.Number, Date: r.Day.Format(portalDateLayout),
				Value: gstAmount(r.NoteValuePaise), PlaceOfSupply: r.PlaceOfSupply}
		})
		addItem(&note.Items, r.RateBps, r.Gstr1Tax)
	}
}

func gstHSN(rows []query.HSNRow) []gstHSNJSON {
	var out []gstHSNJSON // nil when there is none, so the key is left out
	for i, r := range rows {
		out = append(out, gstHSNJSON{Num: i + 1, HSN: r.HSN, UQC: r.UQC, Quantity: r.Quantity, gstTaxJSON: gstTax(r.RateBps, r.Gstr1Tax)})
	}
	return out
}

// noteType is table 9B's note type: C a credit note, D a debit note.
func noteType(debit bool) string {
	if debit {
		return "D"
	}
	return "C"
}

// gstDocs groups the series by table 13's nature: 1 is invoices for outward supply, 4 debit notes, 5 credit notes.
func gstDocs(rows []query.DocRow) *gstDocSectionJSON {
	if len(rows) == 0 {
		return nil
	}
	out, natures := &gstDocSectionJSON{}, map[string]*gstDocDetailJSON{}
	for _, r := range rows {
		detail := keyed(natures, &out.Details, r.Nature, func() *gstDocDetailJSON {
			num := 5
			switch {
			case strings.EqualFold(r.Nature, natureInvoices):
				num = 1
			case strings.EqualFold(r.Nature, natureDebitNotes):
				num = 4
			}
			return &gstDocDetailJSON{Num: num, Type: r.Nature}
		})
		detail.Docs = append(detail.Docs, gstDocJSON{Num: len(detail.Docs) + 1, From: r.From, To: r.To, Total: r.Total, Cancelled: r.Cancelled, Net: r.Net})
	}
	return out
}

// writeGstr1JSON writes the portal file and answers the section rows it was made of.
func writeGstr1JSON(w io.Writer, v query.Gstr1View) (int, error) {
	g := v.Return
	if err := json.NewEncoder(w).Encode(gstr1Portal(v)); err != nil {
		return 0, fmt.Errorf("gstr-1 json: %w", err)
	}
	return len(g.B2B) + len(g.B2CL) + len(g.B2CS) + len(g.CDNR) + len(g.CDNUR) + len(g.Nil) + len(g.HSNB2B) + len(g.HSNB2C) + len(g.Docs), nil
}
