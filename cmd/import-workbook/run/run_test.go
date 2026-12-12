package run_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/cmd/import-workbook/client"
	"github.com/leadkart/leadkart-go/cmd/import-workbook/run"
	"github.com/leadkart/leadkart-go/cmd/import-workbook/workbook"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/httpmw"
)

// landing is one Land call the fake got.
type landing struct {
	kind string
	req  client.Request
}

// fakeLander answers every row created, or as state says (by kind and source key), and records each call.
type fakeLander struct {
	calls []landing
	state func(kind, key string) bulkimport.State
	fail  func(kind string, req client.Request) error
}

func (f *fakeLander) Land(_ context.Context, kind string, req client.Request) (client.Answer, error) {
	f.calls = append(f.calls, landing{kind: kind, req: req})
	if f.fail != nil {
		if err := f.fail(kind, req); err != nil {
			return client.Answer{}, err
		}
	}
	ans := client.Answer{ImportID: "import-" + kind}
	for i, r := range req.Rows {
		st := bulkimport.StateCreated
		if f.state != nil {
			st = f.state(kind, r["source_key"])
		}
		ans.Results = append(ans.Results, client.Landed{Index: i, SourceKey: r["source_key"], State: st})
	}
	return ans, nil
}

func (f *fakeLander) dryRuns(kind string) []client.Request { return f.of(kind, true) }
func (f *fakeLander) commits(kind string) []client.Request { return f.of(kind, false) }
func (f *fakeLander) of(kind string, dry bool) []client.Request {
	var out []client.Request
	for _, c := range f.calls {
		if c.kind == kind && c.req.DryRun == dry {
			out = append(out, c.req)
		}
	}
	return out
}

func v1(kind string) workbook.Sheet {
	for _, s := range workbook.V1() {
		if s.Key == kind {
			return s
		}
	}
	panic(kind)
}

// sheet is a sheet of kind with one row per members map, numbered from row 2.
func sheet(kind string, rows ...map[string]string) workbook.SheetData {
	s := v1(kind)
	sd := workbook.SheetData{Sheet: s}
	for _, c := range s.Columns {
		sd.Headers = append(sd.Headers, c.Name)
	}
	for i, m := range rows {
		cells := map[string]string{}
		for _, c := range s.Columns {
			if !c.Info() {
				cells[c.Name] = m[c.Member]
			}
		}
		sd.Rows = append(sd.Rows, workbook.Row{Number: i + 2, Cells: cells, Members: m})
	}
	return sd
}

// keyed is n rows whose source keys are prefix1..prefixN, each changed by edit when not nil.
func keyed(n int, prefix string, edit func(i int, m map[string]string)) []map[string]string {
	out := make([]map[string]string, n)
	for i := range out {
		out[i] = map[string]string{"source_key": prefix + strconv.Itoa(i+1), "name": "Row " + strconv.Itoa(i+1)}
		if edit != nil {
			edit(i, out[i])
		}
	}
	return out
}

func importBook(t *testing.T, l run.Lander, dryRun bool, sheets ...workbook.SheetData) ([]run.SheetSummary, string) {
	t.Helper()
	var out bytes.Buffer
	sums, err := run.Import(t.Context(), l, &workbook.Book{Version: 1, Sheets: sheets}, run.Options{DryRun: dryRun, FileName: "synthetic-v1.xlsx", Out: &out})
	require.NoError(t, err)
	return sums, out.String()
}

func TestImport_RunsEveryDryRunBeforeAnyCommitInLinkOrder(t *testing.T) {
	t.Parallel()
	l := &fakeLander{}
	var sheets []workbook.SheetData
	var kinds []string
	for _, s := range workbook.V1() {
		sheets = append(sheets, sheet(s.Key, keyed(2, "K", func(i int, m map[string]string) {
			m["party_kind"] = []string{"Customer", "Supplier"}[i]
		})...))
		for _, k := range s.Kinds {
			kinds = append(kinds, k.Kind)
		}
	}
	importBook(t, l, false, sheets...)
	var got []string
	for _, c := range l.calls {
		got = append(got, fmt.Sprintf("%s dry=%t", c.kind, c.req.DryRun))
	}
	var want []string
	for _, dry := range []bool{true, false} {
		for _, k := range kinds {
			want = append(want, fmt.Sprintf("%s dry=%t", k, dry))
		}
	}
	require.Equal(t, want, got)
	for _, k := range kinds {
		commit := l.commits(k)[0]
		require.Equal(t, "import-"+k, commit.ImportID, "the commit carries the dry run's import id")
		require.Nil(t, commit.AssumeKeys, "a commit never carries assume_keys")
		require.Equal(t, "synthetic-v1.xlsx", commit.FileName)
	}
}

func TestImport_AssumeKeysCarryOnlyReferencedParents(t *testing.T) {
	t.Parallel()
	products := sheet("products", keyed(1141, "", nil)...)
	l := &fakeLander{state: func(kind, key string) bulkimport.State {
		if kind == "products" && key == "1003" {
			return bulkimport.StateToFix
		}
		return bulkimport.StateCreated
	}}
	batches := sheet("batches",
		map[string]string{"source_key": "B1", "batch_number": "B1", "product_key": "1001"},
		map[string]string{"source_key": "B2", "batch_number": "B2", "product_key": "1002"},
		map[string]string{"source_key": "B3", "batch_number": "B3", "product_key": "1002"},
		map[string]string{"source_key": "B4", "batch_number": "B4", "product_key": "1003"}, // to fix on its dry run
		map[string]string{"source_key": "B5", "batch_number": "B5", "product_key": "9999"}, // not in the workbook
	)
	importBook(t, l, true, products, batches)
	dry := l.dryRuns("batches")
	require.Len(t, dry, 1)
	require.Equal(t, map[string][]string{"products": {"1001", "1002"}}, dry[0].AssumeKeys)
	for _, p := range l.dryRuns("products") {
		require.Nil(t, p.AssumeKeys, "no product links a supplier here, and no key repeats")
	}
}

func TestImport_LinksAssumeTheirParentsKind(t *testing.T) {
	t.Parallel()
	l := &fakeLander{}
	importBook(t, l, true,
		sheet("suppliers", keyed(2, "S", nil)...),
		sheet("products", map[string]string{"source_key": "P1", "name": "P", "manufacturer_key": "S1"}),
		sheet("batches", map[string]string{"source_key": "B1", "batch_number": "B1", "product_key": "P1", "manufacturer_key": "S2"}),
		sheet("customers", keyed(1, "C", nil)...),
		sheet("opening_bills",
			map[string]string{"source_key": "O1", "party_kind": "Customer", "party_key": "C1", "bill_number": "1"},
			map[string]string{"source_key": "O2", "party_kind": " supplier ", "party_key": "S1", "bill_number": "2"},
			map[string]string{"source_key": "O3", "party_kind": "Customer", "party_key": "S2", "bill_number": "3"}, // S2 is no customer
		),
	)
	require.Equal(t, map[string][]string{"suppliers": {"S1"}}, l.dryRuns("products")[0].AssumeKeys)
	require.Equal(t, map[string][]string{"products": {"P1"}, "suppliers": {"S2"}}, l.dryRuns("batches")[0].AssumeKeys)
	require.Equal(t, map[string][]string{"customer_accounts": {"C1"}}, l.dryRuns("opening_receivables")[0].AssumeKeys)
	require.Equal(t, map[string][]string{"suppliers": {"S1"}}, l.dryRuns("opening_payables")[0].AssumeKeys)
	require.Equal(t, map[string][]string{"customers": {"C1"}}, l.dryRuns("customer_accounts")[0].AssumeKeys)
}

func TestImport_DuplicateKeysAcrossChunksAreAssumed(t *testing.T) {
	t.Parallel()
	rows := keyed(1201, "P", nil)
	rows[1100]["source_key"] = "P1" // chunk 3 repeats the first row's key
	rows[1101]["source_key"] = "P2" // and the second's, which was to fix: not landed, so not assumed
	l := &fakeLander{state: func(_, key string) bulkimport.State {
		if key == "P2" {
			return bulkimport.StateToFix
		}
		return bulkimport.StateCreated
	}}
	importBook(t, l, true, sheet("products", rows...))
	dry := l.dryRuns("products")
	require.Len(t, dry, 3)
	require.Nil(t, dry[0].AssumeKeys)
	require.Nil(t, dry[1].AssumeKeys)
	require.Equal(t, map[string][]string{"products": {"P1"}}, dry[2].AssumeKeys)
}

func TestImport_ChunksOf500(t *testing.T) {
	t.Parallel()
	l := &fakeLander{}
	importBook(t, l, false, sheet("products", keyed(1201, "P", nil)...))
	for _, phase := range [][]client.Request{l.dryRuns("products"), l.commits("products")} {
		require.Len(t, phase, 3)
		var sizes []int
		var last []bool
		for _, r := range phase {
			sizes, last = append(sizes, len(r.Rows)), append(last, r.LastChunk)
		}
		require.Equal(t, []int{500, 500, 201}, sizes)
		require.Equal(t, []bool{false, false, true}, last)
	}
	dry := l.dryRuns("products")
	require.Empty(t, dry[0].ImportID, "the first dry run takes its import id from Go")
	require.Equal(t, "import-products", dry[1].ImportID)
	require.Equal(t, "import-products", dry[2].ImportID)
	for _, c := range l.commits("products") {
		require.Equal(t, "import-products", c.ImportID)
	}
	require.Equal(t, "P501", l.commits("products")[1].Rows[0]["source_key"])
}

// The API refuses a body of 1 MiB or more: long rows are sent in fewer rows a chunk.
func TestImport_ChunksStayUnderTheBodyLimit(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 3000)
	rows := keyed(900, "P", func(_ int, m map[string]string) { m["composition"] = long })
	rows[899]["source_key"] = "P1" // a repeat, so the last chunk carries assume_keys too
	l := &fakeLander{}
	importBook(t, l, false, sheet("products", rows...))
	require.Less(t, run.MaxChunkBytes, httpmw.DefaultMaxBodyBytes)
	for _, phase := range [][]client.Request{l.dryRuns("products"), l.commits("products")} {
		require.Greater(t, len(phase), 2)
		var keys []string
		for _, r := range phase {
			body, err := json.Marshal(r)
			require.NoError(t, err)
			require.Less(t, len(body), run.MaxChunkBytes)
			for _, row := range r.Rows {
				keys = append(keys, row["source_key"])
			}
		}
		require.Len(t, keys, 900)
		require.Equal(t, "P1", keys[0])
		require.Equal(t, "P899", keys[898])
	}
}

func TestImport_ARowOverTheBodyLimitStopsBeforeAnyCommit(t *testing.T) {
	t.Parallel()
	rows := keyed(2, "P", nil)
	rows[1]["composition"] = strings.Repeat("x", run.MaxChunkBytes)
	l := &fakeLander{}
	_, err := run.Import(t.Context(), l, &workbook.Book{Sheets: []workbook.SheetData{sheet("products", rows...)}}, run.Options{FileName: "w.xlsx", Out: &bytes.Buffer{}})
	require.ErrorContains(t, err, "Products row 3")
	require.Empty(t, l.commits("products"))
}

func TestImport_DryRunCommitsNothing(t *testing.T) {
	t.Parallel()
	l := &fakeLander{}
	sums, out := importBook(t, l, true, sheet("suppliers", keyed(3, "S", nil)...))
	require.Len(t, l.calls, 1)
	require.True(t, l.calls[0].req.DryRun)
	require.Contains(t, out, "nothing was written")
	require.Equal(t, 3, sums[0].Created)
}

func TestImport_PrintsEachSheetsCounts(t *testing.T) {
	t.Parallel()
	states := map[string]bulkimport.State{"S2": bulkimport.StateIncomplete, "S3": bulkimport.StateAlreadyThere, "S4": bulkimport.StateToFix, "S5": bulkimport.StateToFix}
	l := &fakeLander{state: func(_, key string) bulkimport.State {
		if s, ok := states[key]; ok {
			return s
		}
		return bulkimport.StateCreated
	}}
	sums, out := importBook(t, l, false, sheet("suppliers", keyed(5, "S", nil)...), sheet("customers"))
	require.Equal(t, []run.SheetSummary{
		{Sheet: "Suppliers", Kind: "suppliers", ImportID: "import-suppliers", Created: 1, Incomplete: 1, AlreadyThere: 1, ToFix: 2},
		{Sheet: "Customers", Kind: "customers"},
		{Sheet: "Customers", Kind: "customer_accounts"},
	}, sums)
	require.Contains(t, out, "Suppliers: created 1 · incomplete 1 · already there 1 · to fix 2\n")
	require.Contains(t, out, "Customers (customers): no rows\n")
	require.Contains(t, out, "Customers (customer_accounts): no rows\n")
}

func TestImport_SkipsARefusedSheetAndNamesIt(t *testing.T) {
	t.Parallel()
	products := sheet("products", keyed(2, "P", nil)...)
	products.Refused = `the sheet has no "Name" column`
	l := &fakeLander{}
	sums, out := importBook(t, l, false, sheet("suppliers", keyed(1, "S", nil)...), products)
	require.Empty(t, l.dryRuns("products"))
	require.Empty(t, l.commits("products"))
	require.Len(t, l.commits("suppliers"), 1)
	require.Equal(t, products.Refused, sums[1].Refused)
	require.Contains(t, out, `Products: refused, the sheet has no "Name" column; not imported`)
}

// An opening difference has no bill number: the importer sends it and Go judges it.
func TestImport_SendsAnOpeningDifferenceWithoutABillNumber(t *testing.T) {
	t.Parallel()
	l := &fakeLander{}
	diff := map[string]string{"source_key": "OB-DIFF", "party_kind": "Customer", "party_key": "C1", "entry": "Opening difference", "open_amount": "-250"}
	importBook(t, l, false, sheet("opening_bills", diff))
	want := map[string]string{"source_key": "OB-DIFF", "party_key": "C1", "entry": "Opening difference", "open_amount": "-250"} // party_kind routes the row and is not sent
	require.Equal(t, []map[string]string{want}, l.commits("opening_receivables")[0].Rows)
}

func TestImport_AFailedDryRunStopsBeforeAnyCommit(t *testing.T) {
	t.Parallel()
	l := &fakeLander{fail: func(kind string, _ client.Request) error {
		if kind == "products" {
			return errors.New("POST /api/v1/inventory/products/bulk: 403 forbidden")
		}
		return nil
	}}
	_, err := run.Import(t.Context(), l, &workbook.Book{Sheets: []workbook.SheetData{
		sheet("suppliers", keyed(1, "S", nil)...), sheet("products", keyed(1, "P", nil)...),
	}}, run.Options{FileName: "w.xlsx", Out: &bytes.Buffer{}})
	require.ErrorContains(t, err, "dry run of Products")
	require.ErrorContains(t, err, "403 forbidden")
	require.ErrorContains(t, err, "nothing was written")
	require.Empty(t, l.commits("suppliers"))
}

func TestImport_AnAnswerForOtherRowsIsAnError(t *testing.T) {
	t.Parallel()
	_, err := run.Import(t.Context(), shortLander{}, &workbook.Book{Sheets: []workbook.SheetData{
		sheet("suppliers", keyed(2, "S", nil)...),
	}}, run.Options{FileName: "w.xlsx", Out: &bytes.Buffer{}})
	require.ErrorContains(t, err, "1 rows for 2")
}

// shortLander answers one row whatever the chunk holds.
type shortLander struct{}

func (shortLander) Land(context.Context, string, client.Request) (client.Answer, error) {
	return client.Answer{ImportID: "i", Results: []client.Landed{{Index: 0, State: bulkimport.StateCreated}}}, nil
}

// fakeRates answers the company's active GST rates (basis points) at its policy version, or err.
type fakeRates struct {
	bps     []int
	version int64
	err     error
}

func (f fakeRates) ActiveGSTRates(context.Context) ([]int, int64, error) {
	return f.bps, f.version, f.err
}

func importWithRates(t *testing.T, rates run.GSTRates, dryRun bool, sheets ...workbook.SheetData) string {
	t.Helper()
	var out bytes.Buffer
	_, err := run.Import(t.Context(), &fakeLander{}, &workbook.Book{Version: 1, Sheets: sheets},
		run.Options{DryRun: dryRun, FileName: "synthetic-v1.xlsx", Out: &out, GSTRates: rates})
	require.NoError(t, err)
	return out.String()
}

// The summary warns, on a dry run and a commit alike, when the workbook's products use a GST % the
// company has no active rate for: it names the percents the workbook uses and the ones it lacks, with
// how many rows each (those products land incomplete). A workbook whose rates the company has prints
// no warning; text that is not a percent is the server's note, not this warning.
func TestImport_WarnsOfAGSTPercentTheCompanyHasNoActiveRateFor(t *testing.T) {
	t.Parallel()
	products := sheet(string(bulkimport.KindProducts), keyed(5, "P", func(i int, m map[string]string) {
		m["gst_percent"] = []string{"5", "12", "18.00", "12", "five"}[i]
	})...)
	seeded := fakeRates{bps: []int{0, 500, 1800, 4000}, version: 1}
	for _, dry := range []bool{true, false} {
		out := importWithRates(t, seeded, dry, products)
		require.Contains(t, out, "warning: the workbook's products use GST % 5, 12, 18; the company has no active GST rate for 12 (2 rows)", "dry run %t", dry)
	}

	none := importWithRates(t, fakeRates{version: 3}, true, products) // every rate deactivated
	require.Contains(t, none, "the company has no active GST rate for 5 (1 row), 12 (2 rows), 18 (1 row)")

	fine := importWithRates(t, seeded, false, sheet(string(bulkimport.KindProducts), keyed(2, "P", func(_ int, m map[string]string) {
		m["gst_percent"] = "18"
	})...))
	require.NotContains(t, fine, "GST")

	unread := importWithRates(t, fakeRates{err: errors.New("403 forbidden")}, true, products)
	require.Contains(t, unread, "warning: could not read the company's GST rates (403 forbidden)")

	noProducts := importWithRates(t, seeded, true, sheet(string(bulkimport.KindSuppliers), keyed(1, "S", nil)...))
	require.NotContains(t, noProducts, "GST")
}

// Final re-review m2: a company whose settings answer policy_version 0 has not been seeded yet (every
// company starts at version 1 with the GST 2.0 rates). A commit then would land every product with a
// GST % incomplete, and a re-run answers them already there, so the run stops before it sends
// anything and says to run again shortly. A dry run writes nothing: it goes on, with the warning.
func TestImport_ACommitWaitsForTheCompanyGSTRatesToBeSeeded(t *testing.T) {
	t.Parallel()
	products := sheet(string(bulkimport.KindProducts), keyed(2, "P", func(_ int, m map[string]string) {
		m["gst_percent"] = "18"
	})...)
	unseeded := fakeRates{version: 0}

	l := &fakeLander{}
	var out bytes.Buffer
	_, err := run.Import(t.Context(), l, &workbook.Book{Version: 1, Sheets: []workbook.SheetData{products}},
		run.Options{FileName: "synthetic-v1.xlsx", Out: &out, GSTRates: unseeded})
	require.ErrorIs(t, err, run.ErrSettingsNotReady)
	require.EqualError(t, err, "the company's settings are still being set up (no GST rates yet): run again in a minute; nothing was written")
	require.Empty(t, l.calls, "nothing is sent, not even a dry run")

	dry := &fakeLander{}
	out.Reset()
	_, err = run.Import(t.Context(), dry, &workbook.Book{Version: 1, Sheets: []workbook.SheetData{products}},
		run.Options{DryRun: true, FileName: "synthetic-v1.xlsx", Out: &out, GSTRates: unseeded})
	require.NoError(t, err)
	require.Len(t, dry.dryRuns(string(bulkimport.KindProducts)), 1)
	require.Contains(t, out.String(), "warning: the company's settings are still being set up (no GST rates yet): a commit now is refused, run it again in a minute")
	require.NotContains(t, out.String(), "has no active GST rate", "the per-percent list waits for the seeded rates")
}

// The customer row lands as the CRM customer first, then as the Orders account under the same key:
// the account's dry run assumes the customer that passed, and each kind has its own import.
func TestRun_LinkOrderPutsCustomersBeforeAccounts(t *testing.T) {
	t.Parallel()
	l := &fakeLander{}
	importBook(t, l, false, sheet("customers",
		map[string]string{"source_key": "C1", "name": "One", "phone": "9000000001", "credit_limit": "5000", "terms_days": "30"},
		map[string]string{"source_key": "C2", "name": "Two"},
	))
	var got []string
	for _, c := range l.calls {
		got = append(got, fmt.Sprintf("%s dry=%t", c.kind, c.req.DryRun))
	}
	require.Equal(t, []string{"customers dry=true", "customer_accounts dry=true", "customers dry=false", "customer_accounts dry=false"}, got)
	require.Equal(t, map[string][]string{"customers": {"C1", "C2"}}, l.dryRuns("customer_accounts")[0].AssumeKeys)
	require.Equal(t, "import-customers", l.commits("customers")[0].ImportID)
	require.Equal(t, "import-customer_accounts", l.commits("customer_accounts")[0].ImportID)
	require.Equal(t, []map[string]string{
		{"source_key": "C1", "name": "One", "phone": "9000000001"},
		{"source_key": "C2", "name": "Two"},
	}, l.commits("customers")[0].Rows, "the lead profile only")
	require.Equal(t, []map[string]string{
		{"source_key": "C1", "credit_limit": "5000", "terms_days": "30"},
		{"source_key": "C2"},
	}, l.commits("customer_accounts")[0].Rows, "the credit terms only")
}

// A customer the dry run held to fix is not assumed for its account: only keys that
// passed a dry run are assumed.
func TestRun_AnAccountAssumesOnlyCustomersThatPassed(t *testing.T) {
	t.Parallel()
	l := &fakeLander{state: func(kind, key string) bulkimport.State {
		if kind == "customers" && key == "C2" {
			return bulkimport.StateToFix
		}
		return bulkimport.StateCreated
	}}
	importBook(t, l, true, sheet("customers", keyed(2, "C", nil)...))
	require.Equal(t, map[string][]string{"customers": {"C1"}}, l.dryRuns("customer_accounts")[0].AssumeKeys)
}
