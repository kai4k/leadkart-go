package query

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
)

// ReportData is what the report template reads.
type ReportData struct {
	printdoc.Sheet

	From, To string
	Columns  []reportperiod.PrintColumn
	Rows     [][]string
	Totals   []string
}

// NewReportData titles a report's table for its period.
func NewReportData(p reportperiod.Printout) *ReportData {
	return &ReportData{
		Sheet: printdoc.Sheet{Meta: printdoc.Meta{Title: p.Title}},
		From:  p.From.Format(time.DateOnly), To: p.To.Format(time.DateOnly),
		Columns: p.Columns, Rows: p.Rows, Totals: p.Totals,
	}
}
