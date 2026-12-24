package tablehttp

import (
	"net/http"
	"net/url"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
)

// The refusal codes of a report or an export.
const (
	CodeReportTooLarge = "report_too_large"
	CodeInvalidFormat  = "invalid_format"
)

// Refusal is a report or export request refused before any byte of its answer.
type Refusal struct {
	Status  int
	Code    string
	Message string
	Fields  map[string][]string
	// MaxRows is the cap a too-large answer names; 0 otherwise.
	MaxRows int
}

// Error lets a [Probe] answer its list's own refusal instead of a 500.
func (r *Refusal) Error() string { return r.Code }

// Write answers the refusal as a problem, with max_rows when it names a cap.
func (r *Refusal) Write(w http.ResponseWriter) {
	p := httpanswer.NewProblem(r.Status, r.Code, r.Message)
	p.Errors = r.Fields
	httpanswer.WriteJSON(w, r.Status, struct {
		httpanswer.Problem
		MaxRows int `json:"max_rows,omitzero"`
	}{p, r.MaxRows})
}

// FromPeriodError is the refusal of a refused period: a bad date is 400, a
// period the report cannot cover is 422.
func FromPeriodError(err *reportperiod.Error) *Refusal {
	r := &Refusal{Status: http.StatusUnprocessableEntity, Code: err.Code, Fields: err.Fields}
	switch err.Code {
	case reportperiod.CodeInvalidPeriod:
		r.Status, r.Message = http.StatusBadRequest, "from and to are dates (YYYY-MM-DD), to not before from"
	case reportperiod.CodePeriodTooLong:
		r.Message = "a period is at most 366 days"
	case reportperiod.CodeInvalidReturnPeriod:
		r.Message = "a return covers one calendar month or one financial-year quarter"
	}
	return r
}

// ParsePeriod reads the from and to of a query.
func ParsePeriod(q url.Values) (reportperiod.Period, *Refusal) {
	p, err := reportperiod.Parse(q.Get("from"), q.Get("to"))
	if err != nil {
		return reportperiod.Period{}, FromPeriodError(err)
	}
	return p, nil
}
