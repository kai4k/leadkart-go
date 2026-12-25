// listspecs.go — the analytics module's lists (ADR 0089).

package ports

import (
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
)

var complianceSpec = &listquery.ListSpec{
	Key: "reports.follow-up-compliances", Route: complianceRoute,
	Sorts:   tablehttp.ReportSorts(complianceColumns(0)),
	Filters: []string{"from", "to", "root", "group", "compare"},
	URLValues: map[string]listquery.Param{
		"from": listquery.Date(), "to": listquery.Date(), "group": listquery.Enum("team"),
		"compare": listquery.Enum(tablehttp.ComparePreviousPeriod, tablehttp.ComparePreviousYear),
	},
}

var repActivitySpec = &listquery.ListSpec{
	Key: "reports.rep-activities", Route: repActivityRoute,
	Sorts:   tablehttp.ReportSorts(repActivityColumns(0)),
	Filters: []string{"from", "to", "root", "group", "compare"},
	URLValues: map[string]listquery.Param{
		"from": listquery.Date(), "to": listquery.Date(), "group": listquery.Enum("team"),
		"compare": listquery.Enum(tablehttp.ComparePreviousPeriod, tablehttp.ComparePreviousYear),
	},
}

var leadSourceSpec = &listquery.ListSpec{
	Key: "reports.lead-source-rois", Route: leadSourceRoute,
	Sorts:     tablehttp.ReportSorts(leadSourceColumns(0)),
	Filters:   []string{"from", "to", "member"},
	URLValues: map[string]listquery.Param{"from": listquery.Date(), "to": listquery.Date()},
}

var marketplaceSpec = &listquery.ListSpec{
	Key: "reports.marketplace-rois", Route: marketplaceRoute,
	Sorts:   tablehttp.ReportSorts(marketplaceColumns(0)),
	Filters: []string{"from", "to", "tier", "group", "compare"},
	URLValues: map[string]listquery.Param{
		"from": listquery.Date(), "to": listquery.Date(), "group": listquery.Enum("tier", "month"),
		"compare": listquery.Enum(tablehttp.ComparePreviousPeriod, tablehttp.ComparePreviousYear),
	},
}

// ListSpecs are the analytics module's lists (ADR 0089).
func ListSpecs() []*listquery.ListSpec {
	return []*listquery.ListSpec{complianceSpec, repActivitySpec, leadSourceSpec, marketplaceSpec}
}
