package listquery_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
)

// One list-key namespace: a module's list is "<module>.<list>" in snake case; a report is
// "reports.<kebab-key>", registered through a module's ListSpecs like any list.
func TestValidKey(t *testing.T) {
	t.Parallel()
	for key, want := range map[string]bool{
		"crm.leads":                true,
		"crm.follow_ups":           true,
		"orders.receivables":       true,
		"notifications.inbox":      true,
		"inventory.product_stock2": true,
		"reports.sales-by-rep":     true,
		"reports.gst":              true,
		"reports.top-10-products":  true,
		"":                         false,
		"crm":                      false,
		"crm.":                     false,
		".leads":                   false,
		"crm.leads.open":           false,
		"CRM.leads":                false,
		"crm.Leads":                false,
		"crm.follow-ups":           false, // a list is snake case
		"crm.follow__ups":          false,
		"crm._leads":               false,
		"crm.leads_":               false,
		"1crm.leads":               false,
		"crm.le ads":               false,
		"reports.sales_by_rep":     false, // a report is kebab case
		"reports.sales--by-rep":    false,
		"reports.-sales":           false,
		"reports.sales-":           false,
		"reports.Sales-by-rep":     false,
		"reports.":                 false,
		"reports.sales.by-rep":     false,
	} {
		if got := listquery.ValidKey(key); got != want {
			t.Errorf("ValidKey(%q) = %v, want %v", key, got, want)
		}
	}
	if listquery.ReportsModule != "reports" {
		t.Fatalf("ReportsModule = %q", listquery.ReportsModule)
	}
}
