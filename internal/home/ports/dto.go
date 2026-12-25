package ports

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/completeness"

	"github.com/leadkart/leadkart-go/internal/home/app/query"
)

// SummaryDto is the wire shape of GET /home/summary. The widgets are the query's read
// models (already in the wire shape); each is a pointer with omitzero, so a widget the
// caller may not see (or another Home's) is absent from the JSON.
type SummaryDto struct {
	Kind        string            `json:"kind"`
	AsOf        string            `json:"as_of"` // RFC 3339 with the company's offset
	CompanyName string            `json:"company_name"`
	Scope       string            `json:"scope"`
	Period      query.PeriodRange `json:"period"`
	Widgets     query.Widgets     `json:"widgets"`
	Addable     []string          `json:"addable"`         // the opt-in widgets the caller may place
	Layout      *query.LayoutView `json:"layout,omitzero"` // absent under impersonation
}

func toDTO(s query.Summary) SummaryDto {
	return SummaryDto{
		Kind: string(s.Kind), AsOf: s.AsOf.Format(time.RFC3339), CompanyName: s.CompanyName, Scope: s.Scope, Period: s.Period, Widgets: s.Widgets,
		Addable: s.Addable, Layout: s.Layout,
	}
}

// DataCompletenessDto is the wire shape of GET /data-completeness. The kinds, the fields (in the global
// order Go owns) and the inbox rows are the query's read models (already in the wire shape); the
// company's gaps are its missing_fields.
type DataCompletenessDto struct {
	Kinds   []query.KindCompleteness  `json:"kinds"`
	Fields  []query.FieldCompleteness `json:"fields"`
	ToFix   []query.ToFixCompleteness `json:"to_fix"`
	Company CompanyCompletenessDto    `json:"company"`
}

// CompanyCompletenessDto is the company profile's own gaps, each with what it blocks.
type CompanyCompletenessDto struct {
	Missing []completeness.Gap `json:"missing"`
}

func toCompletenessDTO(v query.CompletenessView) DataCompletenessDto {
	return DataCompletenessDto{Kinds: v.Kinds, Fields: v.Fields, ToFix: v.ToFix, Company: CompanyCompletenessDto{Missing: v.Company}}
}
