// Package workbooktest writes synthetic v1 import workbooks: seeded, with no real customer data,
// for the importer's tests and for an end-to-end run against a fresh company. Every workbook a
// test reads is one this package wrote.
package workbooktest

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"

	"github.com/xuri/excelize/v2"

	"github.com/leadkart/leadkart-go/cmd/import-workbook/workbook"
)

// Size is how many rows each sheet gets.
type Size struct {
	Suppliers, Products, BatchesPerProduct, Customers, BillsPerParty int
	// Problems adds one row of each problem class ([ProblemRows]) and one cell of each class the
	// importer itself warns about (an HSN typed as a number, a formula with no stored value).
	Problems bool
	// OnAccount adds to Open bills (lane OA, owner 2026-12-14), after the first customer's bills: a numbered
	// on-account receipt ([KeyOnAccountReceipt]), one without a number and two bills without a number; after
	// the first supplier's: a numbered on-account payment carrying a due date and a bill amount (which do
	// not apply), one without a number and a bill without a number; and, last, the numbered receipt again
	// under another key ([KeyOnAccountRepeat]): with Customers = bulkimport.MaxRows it sits in the
	// receivables' second chunk. It needs a customer and a supplier.
	OnAccount bool
	// Owners, when set, names every customer's owner (the Customers sheet's Owner mobile and Owner email; lane OW):
	// a run names a member of the company it imports into, so the customers land owned.
	Owners Owners
}

// Owners is the owner every customer names: by mobile, by sign-in email, or both ("" leaves the cell empty).
type Owners struct{ Mobile, Email string }

// Small is a workbook of a few rows per sheet.
var Small = Size{Suppliers: 3, Products: 4, BatchesPerProduct: 2, Customers: 3, BillsPerParty: 1}

// CutOver is the cut-over date every synthetic workbook names.
const CutOver = "2026-04-01"

// ProblemRow is one row [Size.Problems] adds and how Go is meant to land it.
type ProblemRow struct {
	Sheet, SourceKey string
	State            string // to_fix | incomplete
	Code, Field      string // the reason or note code, and the member it names
}

// The problem rows' source keys.
const (
	KeySupplierNoState = "S-NOSTATE"
	KeyProductNoName   = "P-NONAME"
	KeyProductSKUClash = "P-SKUCLASH"
	KeyProductRetired  = "P-GST12"
	KeyProductNoHSN    = "P-NOHSN"
	KeyBatchWaiting    = "B-WAITING"
	KeyBatchFraction   = "B-FRACTION"
	// KeyBatchNoNumber and KeyBatchNoNumber2 are two rows of one product with an empty Batch number: both
	// land incomplete, each keyed by its source key, and their stock counts (owner 2026-12-14).
	KeyBatchNoNumber  = "B-NONUMBER"
	KeyBatchNoNumber2 = "B-NONUMBER2"
	KeyCustomerNoName = "C-NONAME"
	// KeyCustomerPhoneClash repeats the first customer's mobile under its own key and name; it follows the
	// customers directly, so with Customers = bulkimport.MaxRows it opens the sheet's second chunk.
	KeyCustomerPhoneClash = "C-PHONECLASH"
	KeyBillUnknownParty   = "OB-NOPARTY"
	KeyBillDuplicate      = "OB-C0001-1" // repeats the first customer's first bill (Small and up)
	// KeyCustomerNoOwner names an owner by a mobile no member holds: it lands unowned, waiting for that member.
	KeyCustomerNoOwner = "C-NOOWNER"
	// KeyBillSuffixed repeats the same bill under the key the MARG builder gives a repeated key (final
	// review I1): another source key, the same party, number and date, so it clashes with the posted bill.
	KeyBillSuffixed     = "OB-C0001-1#2"
	keyProductHSNNumber = "P-HSNNUMBER"
	keyBatchFormula     = "B-FORMULA"
	unknownCustomerKey  = "C-UNKNOWN"
	// unheldOwnerMobile is a synthetic mobile no member of a test company holds.
	unheldOwnerMobile = "9829099999"
	retiredGSTPercent = "12"
	firstProductSKU   = "SKU-P0001"
)

// The rows [Size.OnAccount] adds: on-account receipts and payments, with a number and without, bills
// without a number (they land incomplete), and the numbered receipt again under another key.
const (
	KeyOnAccountReceipt         = "OA-C0001-1"
	KeyOnAccountReceiptNoNumber = "OA-C0001-N"
	KeyOnAccountPayment         = "OA-S0001-1"
	KeyOnAccountPaymentNoNumber = "OA-S0001-N"
	KeyOnAccountRepeat          = "OA-C0001-1#2"
	KeyBillNoNumber             = "OB-C0001-NONUM-1"
	KeyBillNoNumberAgain        = "OB-C0001-NONUM-2"
	KeySupplierBillNoNumber     = "OB-S0001-NONUM-1"
)

// ProblemRows are the rows [Size.Problems] adds, each with the state and code Go is meant to give
// it (the end-to-end run asserts them against the real API).
func ProblemRows() []ProblemRow {
	return []ProblemRow{
		// A row that only lacks data lands incomplete (ADR 0081, 2026-12-14): the gap is in its missing fields.
		{Sheet: "Suppliers", SourceKey: KeySupplierNoState, State: "incomplete", Field: "state"},
		{Sheet: "Products", SourceKey: KeyProductNoName, State: "to_fix", Code: "required", Field: "name"},
		{Sheet: "Products", SourceKey: KeyProductSKUClash, State: "to_fix", Code: "clashes_with", Field: "sku"},
		{Sheet: "Products", SourceKey: KeyProductRetired, State: "incomplete", Code: "gst_rate_not_active", Field: "gst_rate"},
		{Sheet: "Products", SourceKey: KeyProductNoHSN, State: "incomplete", Field: "hsn_code"},
		{Sheet: "Batches", SourceKey: KeyBatchWaiting, State: "to_fix", Code: "waiting_for", Field: "product_key"},
		// A fraction lands with no stock and a note quoting it, never rounded; the rest of the row is whole.
		{Sheet: "Batches", SourceKey: KeyBatchFraction, State: "incomplete", Code: "not_whole", Field: "opening_stock"},
		{Sheet: "Batches", SourceKey: KeyBatchNoNumber, State: "incomplete", Field: "batch_number"},
		{Sheet: "Batches", SourceKey: KeyBatchNoNumber2, State: "incomplete", Field: "batch_number"},
		{Sheet: "Customers", SourceKey: KeyCustomerNoName, State: "to_fix", Code: "required", Field: "name"},
		{Sheet: "Customers", SourceKey: KeyCustomerPhoneClash, State: "incomplete", Code: "phone_shared_blanked", Field: "phone"},
		{Sheet: "Customers", SourceKey: KeyCustomerNoOwner, State: "incomplete", Code: "no_member", Field: "owner_mobile"},
		{Sheet: "Open bills", SourceKey: KeyBillUnknownParty, State: "to_fix", Code: "waiting_for", Field: "party_key"},
		// The one reason that names no field: it names the earlier row by its ref (BFF_API_CHANGES 5q).
		{Sheet: "Open bills", SourceKey: KeyBillDuplicate, State: "to_fix", Code: "duplicate_in_workbook"},
		{Sheet: "Open bills", SourceKey: KeyBillSuffixed, State: "to_fix", Code: "clashes_with", Field: "bill_number"},
	}
}

// Build writes a seeded synthetic v1 workbook: the Read me sheet and the five sheets in link order,
// every column of [workbook.V1] in order. Text cells are text (HSN, PIN and mobile included) and
// money and whole numbers are Excel numbers, so a clean workbook reads with no warning.
func Build(seed int64, size Size) *excelize.File {
	f := excelize.NewFile()
	g := &gen{f: f, rnd: rand.New(rand.NewPCG(uint64(seed), 0x1eadca27))} //nolint:gosec // synthetic test data, not security
	must(f.SetSheetName("Sheet1", workbook.ReadMeSheet))
	g.readMe()
	sheets := workbook.V1()
	for _, s := range sheets {
		_, err := f.NewSheet(s.Name)
		must(err)
		names := make([]any, len(s.Columns))
		for i, c := range s.Columns {
			names[i] = c.Name
		}
		must(f.SetSheetRow(s.Name, "A1", &names))
	}
	g.suppliers(sheets[0], size)
	g.products(sheets[1], size)
	g.batches(sheets[2], size)
	g.customers(sheets[3], size)
	g.bills(sheets[4], size)
	return f
}

// Write saves f in a fresh temporary directory of tb and returns its path.
func Write(tb testing.TB, f *excelize.File) string {
	tb.Helper()
	path := filepath.Join(tb.TempDir(), "synthetic-v1.xlsx")
	if err := Save(f, path); err != nil {
		tb.Fatalf("workbooktest: save: %v", err)
	}
	return path
}

// typedFormula is a formula cell with no stored value as excelize writes it: typed as computed text.
var typedFormula = regexp.MustCompile(`(<c [^>]*?) t="str"(><f>[^<]*</f></c>)`)

// Save writes f to path, a formula with no stored value left untyped, as openpyxl writes one:
// typed as computed text it reads as a formula whose result is empty.
func Save(f *excelize.File, path string) error {
	saved, err := f.WriteToBuffer()
	if err != nil {
		return err
	}
	zr, err := zip.NewReader(bytes.NewReader(saved.Bytes()), int64(saved.Len()))
	if err != nil {
		return err
	}
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	for _, e := range zr.File {
		rc, err := e.Open()
		if err != nil {
			return err
		}
		body, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			return err
		}
		w, err := zw.Create(e.Name)
		if err != nil {
			return err
		}
		if _, err := w.Write(typedFormula.ReplaceAll(body, []byte("$1$2"))); err != nil {
			return err
		}
	}
	if err := zw.Close(); err != nil {
		return err
	}
	return os.WriteFile(path, out.Bytes(), 0o600)
}

// CellOf is the cell reference of column name on row (1-based, the header is row 1) of sheet s.
func CellOf(s workbook.Sheet, name string, row int) string {
	for i, c := range s.Columns {
		if c.Name == name {
			ref, err := excelize.CoordinatesToCellName(i+1, row)
			must(err)
			return ref
		}
	}
	panic("workbooktest: no column " + name + " on " + s.Name)
}

type gen struct {
	f   *excelize.File
	rnd *rand.Rand
	// row is the next row of each sheet.
	row map[string]int
	// makers are the manufacturer suppliers' keys and names.
	makers [][2]string
	// productKeys are the products' keys, in order.
	productKeys []string
	// firstMobile is the first customer's mobile.
	firstMobile string
}

func (g *gen) readMe() {
	rows := [][]any{
		{workbook.VersionLabel, workbook.Version},
		{workbook.SourceLabel, "Synthetic"},
		{workbook.YearLabel, "2025-26"},
		{workbook.CutOverLabel, CutOver},
	}
	for i, r := range rows {
		must(g.f.SetSheetRow(workbook.ReadMeSheet, "A"+strconv.Itoa(i+1), &r))
	}
}

// put writes one row of s: values by column name; a column not named stays empty.
func (g *gen) put(s workbook.Sheet, values map[string]any) {
	if g.row == nil {
		g.row = map[string]int{}
	}
	n := g.row[s.Name]
	if n == 0 {
		n = 2
	}
	g.row[s.Name] = n + 1
	cells := make([]any, len(s.Columns))
	for i, c := range s.Columns {
		if v, ok := values[c.Name]; ok {
			cells[i] = v
		}
	}
	must(g.f.SetSheetRow(s.Name, "A"+strconv.Itoa(n), &cells))
}

// pan is a valid company PAN (the fourth letter C).
func (g *gen) pan() string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	letters := func(n int) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = alphabet[g.rnd.IntN(len(alphabet))]
		}
		return string(b)
	}
	return letters(3) + "C" + letters(1) + fmt.Sprintf("%04d", g.rnd.IntN(10000)) + letters(1)
}

// gstin is a valid Delhi GSTIN (state code 07) over pan.
func gstin(pan string) string { return "07" + pan + "1Z5" }

func (g *gen) mobile() string { return strconv.Itoa(9_000_000_000 + g.rnd.IntN(999_999_999)) }

func (g *gen) suppliers(s workbook.Sheet, size Size) {
	for i := 1; i <= size.Suppliers; i++ {
		key := fmt.Sprintf("S%04d", i)
		name := fmt.Sprintf("Synthetic Pharma %d Pvt Ltd", i)
		kind := "Supplier"
		row := map[string]any{}
		if i%2 == 1 {
			kind = "Manufacturer"
			g.makers = append(g.makers, [2]string{key, name})
			row["Manufacturing licence"] = fmt.Sprintf("MFG/DL/2024/%04d", i)
		}
		pan := g.pan()
		for k, v := range map[string]any{
			"Source key": key, "Name": name, "Kind": kind, "Address 1": fmt.Sprintf("Plot %d, Industrial Area", i),
			"City": "New Delhi", "PIN": "110020", "State": "Delhi", "GSTIN": gstin(pan), "PAN": pan,
			"Drug licence": fmt.Sprintf("DL-20B-%05d", i), "Mobile": g.mobile(), "Email": fmt.Sprintf("supplier%d@example.com", i),
			"Payment terms (days)": 30, "Status": "Active",
		} {
			row[k] = v
		}
		g.put(s, row)
	}
	if size.Problems {
		g.put(s, map[string]any{"Source key": KeySupplierNoState, "Name": "Synthetic Supplier Without State", "Kind": "Supplier"})
	}
}

func (g *gen) productRow(i int, key string) map[string]any {
	row := map[string]any{
		"Source key": key, "Name": fmt.Sprintf("Synthetic Tablet %d", i), "SKU": fmt.Sprintf("SKU-P%04d", i),
		"Packing": "10x10", "Dosage form": "Tablet", "HSN": "30049099", "GST %": []string{"5", "18"}[i%2],
		"Own brand": []string{"Yes", "No"}[i%2], "Status": "Active", "Category": "General",
		"Salt / composition": "Paracetamol 500 mg", "Drug schedule": "Schedule H",
		"Sale rate (₹)": float64(40+g.rnd.IntN(60)) + 0.5,
	}
	if len(g.makers) > 0 {
		m := g.makers[i%len(g.makers)]
		row["Contract manufacturer"], row["Contract manufacturer key"] = m[1], m[0]
	}
	return row
}

func (g *gen) products(s workbook.Sheet, size Size) {
	for i := 1; i <= size.Products; i++ {
		key := fmt.Sprintf("P%04d", i)
		g.productKeys = append(g.productKeys, key)
		g.put(s, g.productRow(i, key))
	}
	if !size.Problems {
		return
	}
	noName := g.productRow(9001, KeyProductNoName)
	delete(noName, "Name")
	g.put(s, noName)
	clash := g.productRow(9002, KeyProductSKUClash)
	clash["SKU"] = firstProductSKU
	g.put(s, clash)
	retired := g.productRow(9003, KeyProductRetired)
	retired["GST %"] = retiredGSTPercent
	g.put(s, retired)
	noHSN := g.productRow(9004, KeyProductNoHSN)
	delete(noHSN, "HSN")
	g.put(s, noHSN)
	hsnNumber := g.productRow(9005, keyProductHSNNumber)
	hsnNumber["HSN"] = 4011 // an HSN of 04011 typed as a number: the importer warns
	g.put(s, hsnNumber)
}

func (g *gen) batchRow(product string, n int) map[string]any {
	mrp := float64(50+g.rnd.IntN(150)) + 0.5
	expiry := fmt.Sprintf("2027-%02d", 1+g.rnd.IntN(12))
	batch := fmt.Sprintf("B%s%02d", product[1:], n)
	row := map[string]any{
		"Source key": fmt.Sprintf("%s|%s|%s|%.2f", product, batch, expiry, mrp), "Product key": product,
		"Batch number": batch, "Expiry (YYYY-MM)": expiry, "Mfg date": "2026-01-15", "MRP (₹)": mrp,
		"Purchase rate (₹)": mrp / 2, "Opening stock": 10 + g.rnd.IntN(500),
	}
	if len(g.makers) > 0 {
		m := g.makers[n%len(g.makers)]
		row["Manufacturer"], row["Manufacturer key"] = m[1], m[0]
		row["Manufacturing licence"] = "MFG/DL/2024/0001"
	}
	return row
}

func (g *gen) batches(s workbook.Sheet, size Size) {
	for _, p := range g.productKeys {
		for n := 1; n <= size.BatchesPerProduct; n++ {
			g.put(s, g.batchRow(p, n))
		}
	}
	if !size.Problems {
		return
	}
	waiting := g.batchRow(KeyProductSKUClash, 1)
	waiting["Source key"] = KeyBatchWaiting
	g.put(s, waiting)
	fraction := g.batchRow("P0001", 91)
	fraction["Source key"], fraction["Opening stock"] = KeyBatchFraction, 2.5
	g.put(s, fraction)
	for i, key := range []string{KeyBatchNoNumber, KeyBatchNoNumber2} {
		numberless := g.batchRow("P0001", 93+i)
		numberless["Source key"] = key
		delete(numberless, "Batch number")
		g.put(s, numberless)
	}
	formula := g.batchRow("P0001", 92)
	formula["Source key"] = keyBatchFormula
	delete(formula, "Opening stock")
	g.put(s, formula)
	cell := CellOf(s, "Opening stock", g.row[s.Name]-1)
	must(g.f.SetCellFormula(s.Name, cell, "=F2+G2")) // no stored value: the importer warns and sends ""
}

func (g *gen) customerRow(i int, key string) map[string]any {
	pan := g.pan()
	return map[string]any{
		"Source key": key, "Name": fmt.Sprintf("Synthetic Medicals %d", i), "Contact name": fmt.Sprintf("Contact %d", i),
		"Address 1": fmt.Sprintf("Shop %d, Main Market", i), "City": "New Delhi", "District": "South Delhi",
		"PIN": "110017", "State": "Delhi", "GSTIN": gstin(pan), "PAN": pan,
		"Drug licence numbers": fmt.Sprintf("DL-20-%05d, DL-21-%05d", i, i), "Mobile": g.mobile(),
		"Email": fmt.Sprintf("customer%d@example.com", i), "Credit limit (₹)": 50000, "Terms (days)": 30,
		"Business type": "PCD", "Medicine system": "Allopathic",
	}
}

func (g *gen) customers(s workbook.Sheet, size Size) {
	for i := 1; i <= size.Customers; i++ {
		row := g.customerRow(i, fmt.Sprintf("C%04d", i))
		if size.Owners.Mobile != "" {
			row["Owner mobile"] = size.Owners.Mobile
		}
		if size.Owners.Email != "" {
			row["Owner email"] = size.Owners.Email
		}
		if i == 1 {
			g.firstMobile, _ = row["Mobile"].(string)
		}
		g.put(s, row)
	}
	if size.Problems && size.Customers > 0 {
		clash := g.customerRow(9002, KeyCustomerPhoneClash)
		clash["Mobile"] = g.firstMobile
		g.put(s, clash)
	}
	if size.Problems {
		noOwner := g.customerRow(9003, KeyCustomerNoOwner)
		noOwner["Owner mobile"] = unheldOwnerMobile
		g.put(s, noOwner)
		row := g.customerRow(9001, KeyCustomerNoName)
		delete(row, "Name")
		g.put(s, row)
	}
}

func (g *gen) bill(partyKind, party string, n int) map[string]any {
	amount := float64(1000 + g.rnd.IntN(90000))
	return map[string]any{
		"Source key": fmt.Sprintf("OB-%s-%d", party, n), "Party kind": partyKind, "Party key": party, "Entry": "Bill",
		"Bill number": fmt.Sprintf("%s/25-26/%04d", party, n), "Bill date": "2026-03-10", "Due date": "2026-04-09",
		"Bill amount (₹)": amount, "Open amount (₹)": amount / 2,
	}
}

func (g *gen) bills(s workbook.Sheet, size Size) {
	for i := 1; i <= size.Customers; i++ {
		party := fmt.Sprintf("C%04d", i)
		for n := 1; n <= size.BillsPerParty; n++ {
			g.put(s, g.bill("Customer", party, n))
		}
		if i == 1 && size.OnAccount {
			g.onAccount(s, "Customer")
		}
	}
	for i := 1; i <= size.Suppliers; i++ {
		party := fmt.Sprintf("S%04d", i)
		for n := 1; n <= size.BillsPerParty; n++ {
			g.put(s, g.bill("Supplier", party, n))
		}
		if i == 1 && size.OnAccount {
			g.onAccount(s, "Supplier")
		}
	}
	if size.Customers > 0 {
		// One opening difference: it has no bill number.
		g.put(s, map[string]any{
			"Source key": "OB-C0001-DIFF", "Party kind": "Customer", "Party key": "C0001", "Entry": "Opening difference",
			"Bill date": CutOver, "Open amount (₹)": -250,
		})
	}
	if size.OnAccount && size.Customers > 0 {
		repeat := onAccountRow("Customer", KeyOnAccountRepeat)
		repeat["Bill number"] = "RCPT/C0001/0001"
		g.put(s, repeat)
	}
	if !size.Problems {
		return
	}
	row := g.bill("Customer", unknownCustomerKey, 1)
	row["Source key"] = KeyBillUnknownParty
	g.put(s, row)
	if size.Customers > 0 && size.BillsPerParty > 0 {
		dup := g.bill("Customer", "C0001", 1)
		dup["Source key"] = KeyBillDuplicate
		g.put(s, dup)
		suffixed := g.bill("Customer", "C0001", 1)
		suffixed["Source key"] = KeyBillSuffixed
		g.put(s, suffixed)
	}
}

// onAccount writes the first party's on-account entries and bills without a number ([Size.OnAccount]).
func (g *gen) onAccount(s workbook.Sheet, partyKind string) {
	if partyKind == "Customer" {
		numbered := onAccountRow(partyKind, KeyOnAccountReceipt)
		numbered["Bill number"] = "RCPT/C0001/0001"
		g.put(s, numbered)
		g.put(s, onAccountRow(partyKind, KeyOnAccountReceiptNoNumber))
		for _, key := range []string{KeyBillNoNumber, KeyBillNoNumberAgain} {
			bill := g.bill(partyKind, "C0001", 1)
			bill["Source key"] = key
			delete(bill, "Bill number")
			g.put(s, bill)
		}
		return
	}
	numbered := onAccountRow(partyKind, KeyOnAccountPayment)
	numbered["Bill number"], numbered["Due date"], numbered["Bill amount (₹)"] = "PMT/S0001/0001", "2026-04-14", 900
	g.put(s, numbered)
	g.put(s, onAccountRow(partyKind, KeyOnAccountPaymentNoNumber))
	bill := g.bill(partyKind, "S0001", 1)
	bill["Source key"] = KeySupplierBillNoNumber
	delete(bill, "Bill number")
	g.put(s, bill)
}

// onAccountRow is an on-account entry of the first party of partyKind without a number: a receipt of a
// customer, a payment to a supplier, a credit of 500 rupees.
func onAccountRow(partyKind, key string) map[string]any {
	party, entry := "C0001", "On-account receipt"
	if partyKind == "Supplier" {
		party, entry = "S0001", "On-account payment"
	}
	return map[string]any{
		"Source key": key, "Party kind": partyKind, "Party key": party, "Entry": entry,
		"Bill date": "2026-03-15", "Open amount (₹)": -500,
	}
}

func must(err error) {
	if err != nil {
		panic("workbooktest: " + err.Error())
	}
}

// SetRawCell rewrites one cell of a workbook [Build] made and [Write] saved at path, as Excel's own
// XML: type t ("e" an error value, "d" an ISO 8601 date, "b" a boolean) and stored value v. excelize
// cannot write an error or an ISO date cell, which other tools do.
func SetRawCell(tb testing.TB, path, sheet, ref, t, v string) {
	tb.Helper()
	index := -1
	if sheet == workbook.ReadMeSheet {
		index = 1
	}
	for i, s := range workbook.V1() {
		if s.Name == sheet {
			index = i + 2 // Build writes the Read me first, then the v1 sheets in order
		}
	}
	if index < 0 {
		tb.Fatalf("workbooktest: no sheet %q", sheet)
	}
	raw, err := os.ReadFile(path) //nolint:gosec // a workbook the test wrote
	if err != nil {
		tb.Fatalf("workbooktest: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		tb.Fatalf("workbooktest: %v", err)
	}
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	target := fmt.Sprintf("xl/worksheets/sheet%d.xml", index)
	cell := regexp.MustCompile(`<c r="` + ref + `"(?: [^>]*?)?(?:/>|>.*?</c>)`)
	found := false
	for _, e := range zr.File {
		rc, err := e.Open()
		if err != nil {
			tb.Fatalf("workbooktest: %v", err)
		}
		body, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			tb.Fatalf("workbooktest: %v", err)
		}
		if e.Name == target {
			found = cell.Match(body)
			body = cell.ReplaceAll(body, []byte(`<c r="`+ref+`" t="`+t+`"><v>`+v+`</v></c>`))
		}
		w, err := zw.Create(e.Name)
		if err != nil {
			tb.Fatalf("workbooktest: %v", err)
		}
		if _, err := w.Write(body); err != nil {
			tb.Fatalf("workbooktest: %v", err)
		}
	}
	if err := zw.Close(); err != nil {
		tb.Fatalf("workbooktest: %v", err)
	}
	if !found {
		tb.Fatalf("workbooktest: no cell %s!%s holding a value", sheet, ref)
	}
	if err := os.WriteFile(path, out.Bytes(), 0o600); err != nil {
		tb.Fatalf("workbooktest: %v", err)
	}
}
