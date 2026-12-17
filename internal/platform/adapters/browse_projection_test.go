package adapters_test

import (
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/platform/adapters/db"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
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
		name, _, _ := strings.Cut(stmt, " ")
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
