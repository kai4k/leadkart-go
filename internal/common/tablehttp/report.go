package tablehttp

import "time"

// Ref names the record a report row is about.
type Ref struct {
	Kind string `json:"kind"` // "order", "bill" or "debit_note"
	ID   string `json:"id"`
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
