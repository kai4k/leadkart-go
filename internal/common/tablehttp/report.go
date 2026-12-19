package tablehttp

import (
	"net/http"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
)

// Ref names the record a report row is about.
type Ref struct {
	Kind string `json:"kind"` // "order", "bill" or "debit_note"
	ID   string `json:"id"`
}

// ReportMeta heads a report.
type ReportMeta struct {
	Key         string
	Title       string
	Period      reportperiod.Period
	GeneratedAt time.Time
}

type periodDto struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type reportDto struct {
	Key         string           `json:"key"`
	Title       string           `json:"title"`
	Period      periodDto        `json:"period"`
	GeneratedAt time.Time        `json:"generated_at"`
	Columns     []ColumnMeta     `json:"columns"`
	Rows        []map[string]any `json:"rows"`
	Totals      map[string]int64 `json:"totals"`
	RowCount    int              `json:"row_count"`
	HasMore     bool             `json:"has_more"`
}

// WriteReport answers the report envelope v0 (ADR 0092): every row of the
// period, or report_too_large over [reportperiod.MaxReportRows].
func WriteReport[T any](w http.ResponseWriter, meta ReportMeta, cols []Column[T], rows []T, ref func(T) *Ref) { // arch-test:bare-any-generic — T is a list's row DTO; it is only handed to the column's Value.
	if len(rows) > reportperiod.MaxReportRows {
		(&Refusal{
			Status: http.StatusUnprocessableEntity, Code: CodeReportTooLarge,
			Message: "too many rows for one report; ask for a shorter period", MaxRows: reportperiod.MaxReportRows,
		}).Write(w)
		return
	}
	dto := reportDto{
		Key: meta.Key, Title: meta.Title,
		Period:      periodDto{From: meta.Period.From.Format(time.DateOnly), To: meta.Period.To.Format(time.DateOnly)},
		GeneratedAt: meta.GeneratedAt,
		Columns:     make([]ColumnMeta, len(cols)),
		Rows:        make([]map[string]any, len(rows)),
		Totals:      map[string]int64{},
		RowCount:    len(rows),
	}
	for i, c := range cols {
		dto.Columns[i] = c.ColumnMeta
		if c.Total {
			dto.Totals[c.Key] = 0
		}
	}
	for i, row := range rows {
		out := make(map[string]any, len(cols)+1)
		for _, c := range cols {
			cell := c.Value(row)
			out[c.Key] = cell.JSON()
			if c.Total {
				dto.Totals[c.Key] += cell.n
			}
		}
		if ref != nil {
			if r := ref(row); r != nil {
				out[refKey] = r
			}
		}
		dto.Rows[i] = out
	}
	httpanswer.WriteJSON(w, http.StatusOK, dto)
}
