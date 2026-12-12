package workbook_test

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/cmd/import-workbook/workbook"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

const docColumns = "| Column | Member | Type | Required |"

// readDocTables returns, per sheet heading ("## <sheet> (`<kind>`)"), the rows
// of the "| Column | Member | Type | Required |" table beneath it, each row as
// "column|member|type|required".
func readDocTables(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var out []string
	heading, inTable := "", false
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "## "):
			heading, inTable = strings.TrimPrefix(line, "## "), false
		case strings.TrimSpace(line) == docColumns:
			inTable = true
			out = append(out, "# "+heading)
		case inTable && strings.HasPrefix(line, "|"):
			cells := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), "|")
			for i := range cells {
				cells[i] = strings.TrimSpace(cells[i])
			}
			if strings.HasPrefix(cells[0], "---") || strings.HasPrefix(cells[0], ":--") {
				continue
			}
			out = append(out, strings.Join(cells, "|"))
		default:
			inTable = false
		}
	}
	return out
}

func sheetsAsRows(sheets []workbook.Sheet) []string {
	var out []string
	for _, s := range sheets {
		out = append(out, "# "+s.Name+" (`"+s.Key+"`)")
		for _, c := range s.Columns {
			typ := string(c.Type)
			if c.Type == workbook.Choice {
				typ += ": " + strings.Join(c.Choices, ", ")
			}
			req := ""
			switch {
			case c.Required:
				req = "Yes"
			case c.RequiredWhen != "":
				req = "When " + c.RequiredWhen
			}
			out = append(out, strings.Join([]string{"`" + c.Name + "`", member(c.Member), typ, req}, "|"))
		}
	}
	return out
}

func member(m string) string {
	if m == "" {
		return ""
	}
	return "`" + m + "`"
}

func TestV1_MatchesTheSpecDoc(t *testing.T) {
	t.Parallel()
	doc := readDocTables(t, "../../../docs/import/workbook-v1.md")
	require.Equal(t, sheetsAsRows(workbook.V1()), doc)
}

func TestV1_LinkOrder(t *testing.T) {
	t.Parallel()
	var kinds []string
	for _, s := range workbook.V1() {
		for _, k := range s.Kinds {
			kinds = append(kinds, k.Kind)
		}
	}
	require.Equal(t, []string{"suppliers", "products", "batches", "customers", "customer_accounts", "opening_receivables", "opening_payables"}, kinds)
}

func TestV1_OnlySourceKeyAndTheNameColumnAreRequired(t *testing.T) {
	t.Parallel()
	for _, s := range workbook.V1() {
		require.Equal(t, "Source key", s.Columns[0].Name)
		for _, c := range s.Columns {
			named := c.Name == "Source key" || c.Name == s.NameColumn
			require.Equal(t, named, c.Required || c.RequiredWhen != "", s.Name+"/"+c.Name)
			require.False(t, c.Required && c.RequiredWhen != "", s.Name+"/"+c.Name)
		}
	}
}

// An opening difference has no bill number: the column is required only on a bill (the carry from
// Task 1), so a sheet without it is read and the importer never refuses a row for it; Go judges.
func TestV1_BillNumberIsRequiredOnlyOnABill(t *testing.T) {
	t.Parallel()
	bills := workbook.V1()[4]
	c, ok := bills.Column("Bill number")
	require.True(t, ok)
	require.False(t, c.Required)
	require.Equal(t, "Entry is Bill", c.RequiredWhen)
}

func TestV1_InformationColumnsComeLastAndCarryNoMember(t *testing.T) {
	t.Parallel()
	for _, s := range workbook.V1() {
		n := len(s.Columns)
		require.Equal(t, "Notes", s.Columns[n-2].Name, s.Name)
		require.Equal(t, "Filled from", s.Columns[n-1].Name, s.Name)
		for _, c := range s.Columns {
			info := c.Name == "Notes" || c.Name == "Filled from"
			require.Equal(t, info, c.Member == "", s.Name+"/"+c.Name)
			require.Equal(t, info, c.Info(), s.Name+"/"+c.Name)
		}
	}
}

func TestV1_NamesAndMembersAreUniquePerSheet(t *testing.T) {
	t.Parallel()
	for _, s := range workbook.V1() {
		names, members := map[string]bool{}, map[string]bool{}
		for _, c := range s.Columns {
			require.False(t, names[c.Name], s.Name+"/"+c.Name)
			names[c.Name] = true
			if !c.Info() {
				require.False(t, members[c.Member], s.Name+"/"+c.Member)
				members[c.Member] = true
			}
			require.Equal(t, c.Type == workbook.Choice, len(c.Choices) > 0, s.Name+"/"+c.Name)
		}
	}
}

func TestSheet_Column(t *testing.T) {
	t.Parallel()
	s := workbook.V1()[0]
	c, ok := s.Column("GSTIN")
	require.True(t, ok)
	require.Equal(t, "gstin", c.Member)
	_, ok = s.Column("Nope")
	require.False(t, ok)
}

func TestV1_ReadMeLabels(t *testing.T) {
	t.Parallel()
	require.Equal(t, 1, workbook.Version)
	require.Equal(t, "Read me", workbook.ReadMeSheet)
	// T1 review: the four labels are the doc's Read me table, in its order
	raw, err := os.ReadFile("../../../docs/import/workbook-v1.md")
	require.NoError(t, err)
	_, readMe, ok := strings.Cut(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n## Read me\n")
	require.True(t, ok)
	readMe, _, _ = strings.Cut(readMe, "\n## ")
	var labels []string
	for _, line := range strings.Split(readMe, "\n") {
		if label, ok := strings.CutPrefix(line, "| `"); ok {
			label, _, _ = strings.Cut(label, "`")
			labels = append(labels, label)
		}
	}
	require.Equal(t, []string{workbook.VersionLabel, workbook.SourceLabel, workbook.YearLabel, workbook.CutOverLabel}, labels)
}

// Every kind a v1 sheet lands as is an import kind; internal/ never imports cmd/, so the tie lives here.
func TestV1Kinds_AreImportKinds(t *testing.T) {
	t.Parallel()
	for _, s := range workbook.V1() {
		require.NotEmpty(t, s.Kinds, s.Key)
		for _, k := range s.Kinds {
			_, ok := bulkimport.ParseKind(k.Kind)
			require.True(t, ok, "%s lands as %s", s.Key, k.Kind)
		}
	}
}

func layoutSheet(t *testing.T, key string) workbook.Sheet {
	t.Helper()
	for _, s := range workbook.V1() {
		if s.Key == key {
			return s
		}
	}
	t.Fatalf("no v1 sheet %q", key)
	return workbook.Sheet{}
}

func kindsOf(s workbook.Sheet) []string {
	var out []string
	for _, k := range s.Kinds {
		out = append(out, k.Kind)
	}
	return out
}

// Customers is the CRM lead profile first, then the Orders credit terms of the same key.
func TestLayout_CustomersLandAsTwoKinds(t *testing.T) {
	t.Parallel()
	s := layoutSheet(t, "customers")
	require.Equal(t, []string{"customers", "customer_accounts"}, kindsOf(s))
	require.Equal(t, []string{"source_key", "credit_limit", "terms_days"}, s.Kinds[1].Members)
	require.NotContains(t, s.Kinds[0].Members, "credit_limit")
	require.NotContains(t, s.Kinds[0].Members, "terms_days")
	require.Contains(t, s.Kinds[0].Members, "source_key")
	require.Contains(t, s.Kinds[0].Members, "business_type")
	require.Nil(t, s.Kinds[0].Filter, "every row lands as both")
	require.Nil(t, s.Kinds[1].Filter)
}

// Open bills splits by Party kind, and the row drops it.
func TestLayout_OpenBillsSplitByPartyKind(t *testing.T) {
	t.Parallel()
	s := layoutSheet(t, "opening_bills")
	require.Equal(t, []string{"opening_receivables", "opening_payables"}, kindsOf(s))
	require.Equal(t, "party_kind", s.RoutedBy)
	for _, k := range s.Kinds {
		require.NotContains(t, k.Members, "party_kind", k.Kind)
		require.Contains(t, k.Members, "party_key", k.Kind)
	}
	customer, supplier := s.Kinds[0].Filter, s.Kinds[1].Filter
	require.True(t, customer(map[string]string{"party_kind": "Customer"}))
	require.True(t, customer(map[string]string{"party_kind": " customer "}))
	require.False(t, customer(map[string]string{"party_kind": "Supplier"}))
	require.True(t, supplier(map[string]string{"party_kind": "SUPPLIER"}))
	for _, blank := range []map[string]string{{}, {"party_kind": " "}, {"party_kind": "Vendor"}} {
		require.False(t, customer(blank) || supplier(blank), "%v is neither", blank)
	}
}

// The doc's "How sheets land" table names each sheet, kind and route as the layout does, in order.
func TestV1_HowSheetsLandMatchesTheDoc(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../docs/import/workbook-v1.md")
	require.NoError(t, err)
	_, section, ok := strings.Cut(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n## How sheets land\n")
	require.True(t, ok)
	section, _, _ = strings.Cut(section, "\n## ")
	var doc []string
	for _, line := range strings.Split(section, "\n") {
		if !strings.HasPrefix(line, "| ") || strings.HasPrefix(line, "| Sheet ") {
			continue
		}
		cells := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), "|")
		doc = append(doc, strings.TrimSpace(cells[0])+"|"+strings.Trim(strings.TrimSpace(cells[1]), "`")+"|"+strings.Trim(strings.TrimSpace(cells[2]), "`"))
	}
	var want []string
	for _, s := range workbook.V1() {
		for _, k := range s.Kinds {
			want = append(want, s.Name+"|"+k.Kind+"|"+k.Path)
		}
	}
	require.Equal(t, want, doc)
}
