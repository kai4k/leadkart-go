package adapters_test

import (
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/platform/adapters/db"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/ports"
)

// forbiddenInBrowse names what a company that has not bought a lead must never read: the identity of the contact. A
// column or field whose name holds one of these may not be in the browse's rows or read models (the masked forms are
// `masked_name` and `masked_pincode`, and the lower-cased search tokens hold the place only).
var forbiddenInBrowse = []string{"contact_name", "contactname", "email", "mobile", "gst_number", "gstnumber", "pan_number", "pannumber", "street", "notes", "logged_by", "loggedby"}

func holdsForbidden(name string) bool {
	l := strings.ToLower(name)
	if l == "pincode" {
		return true
	}
	for _, f := range forbiddenInBrowse {
		if strings.Contains(l, f) {
			return true
		}
	}
	return false
}

// TestBrowse_ProjectionHoldsNoPII: no row type the browse reads into, and no read model it builds, has a field that
// could carry the real name, a number, the street, a note or the full pincode.
func TestBrowse_ProjectionHoldsNoPII(t *testing.T) {
	t.Parallel()
	types := []any{
		db.BrowseNewestRow{}, db.BrowsePriceAscRow{}, db.BrowsePriceDescRow{}, db.BrowseSlotsRow{}, db.BrowseOrderValueRow{},
		db.GetMarketplaceLeadRow{}, db.ListLeadVerificationHistoryRow{},
		query.MarketplaceLead{}, query.MarketplaceLeadDetail{}, query.VerificationCall{},
		// what the company reads about a lead it holds a purchase of: My purchases, the purchase, the allowance statement
		db.ListTenantPurchasesNewestRow{}, db.ListTenantPurchasesOldestRow{}, db.GetLeadPurchaseRow{},
		db.ListAccountEntriesNewestRow{}, db.ListAccountEntriesOldestRow{},
		query.PurchaseView{}, query.PurchaseRecord{}, query.LeadFacts{}, query.WalletEntry{}, query.WalletEntryLead{},
		// and what the API answers
		ports.MarketplaceLeadDto{}, ports.MarketplaceLeadDetailDto{}, ports.PurchaseDto{}, ports.PurchaseLeadDto{},
		ports.LeadWalletEntryDto{}, ports.WalletEntryLeadDto{},
	}
	for _, v := range types {
		rt := reflect.TypeOf(v)
		for f := range rt.Fields() {
			if holdsForbidden(f.Name) {
				t.Errorf("%s.%s could carry what a non-buyer must not read", rt.Name(), f.Name)
			}
		}
	}
}

// TestBrowse_StatementsSelectNoPII: the SQL itself names no such column, so a SELECT * or a later edit cannot slip one in.
func TestBrowse_StatementsSelectNoPII(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("sql/marketplace_browse.sql")
	if err != nil {
		t.Fatal(err)
	}
	comment := regexp.MustCompile(`(?m)--.*$`)
	stmts := strings.Split(string(src), "-- name:")[1:]
	if len(stmts) < 7 {
		t.Fatalf("found %d statements, want the five browses, the detail and the history", len(stmts))
	}
	for _, stmt := range stmts {
		name := strings.Fields(stmt)[0]
		text := comment.ReplaceAllString(stmt, "")
		if regexp.MustCompile(`(?i)select\s+(\w+\.)?\*|\b\w+\.\*`).MatchString(text) {
			t.Errorf("%s selects *", name)
		}
		for _, f := range forbiddenInBrowse {
			if regexp.MustCompile(`(?i)\b\w*` + f + `\w*\b`).MatchString(text) {
				t.Errorf("%s names %q", name, f)
			}
		}
		// The full pincode may appear only as the prefix filter after FROM, never in a select list.
		sel := text
		if i := strings.Index(strings.ToLower(sel), "\nfrom "); i > 0 {
			sel = sel[:i]
		}
		if regexp.MustCompile(`(?i)\bpincode\b`).MatchString(sel) {
			t.Errorf("%s selects the full pincode", name)
		}
	}
}

// TestPurchaseReads_StatementsSelectNoPII: a company that holds a lead reads its masked name and place, never the contact's own
// details, on My purchases, one purchase and the allowance statement either. The same text rules as the browse's apply; the
// lead's pincode is not selected at all there.
func TestPurchaseReads_StatementsSelectNoPII(t *testing.T) {
	t.Parallel()
	comment := regexp.MustCompile(`(?m)--.*$`)
	star := regexp.MustCompile(`(?i)select\s+(\w+\.)?\*|\b\w+\.\*`)
	for _, c := range []struct {
		file  string
		only  string // the one statement to judge, "" for every statement of the file
		count int
	}{
		{"sql/purchases_read.sql", "", 2},
		{"sql/lead_account_entries.sql", "", 2},
		{"sql/lead_purchases.sql", "GetLeadPurchase", 1},
	} {
		src, err := os.ReadFile(c.file)
		if err != nil {
			t.Fatal(err)
		}
		judged := 0
		for _, stmt := range strings.Split(string(src), "-- name:")[1:] {
			name := strings.Fields(stmt)[0]
			if c.only != "" && name != c.only {
				continue
			}
			judged++
			text := comment.ReplaceAllString(stmt, "")
			if star.MatchString(text) {
				t.Errorf("%s selects *", name)
			}
			for _, f := range forbiddenInBrowse {
				if regexp.MustCompile(`(?i)\b\w*` + f + `\w*\b`).MatchString(text) {
					t.Errorf("%s names %q", name, f)
				}
			}
			if regexp.MustCompile(`(?i)\bpincode\b`).MatchString(text) {
				t.Errorf("%s names the full pincode", name)
			}
		}
		if judged != c.count {
			t.Errorf("%s: judged %d statements, want %d", c.file, judged, c.count)
		}
	}
}
