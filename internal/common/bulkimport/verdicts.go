package bulkimport

import "slices"

// RowResult is the verdict of one row, as the answer carries it.
type RowResult struct {
	// Index is the row's place in the chunk's rows, from 0.
	Index int `json:"index"`
	// OK is true when the row has no errors.
	OK bool `json:"ok"`
	// ID is the created record's id (a committed chunk only).
	ID string `json:"id,omitzero"`
	// Errors maps a row field to its codes, in the order they were found.
	Errors map[string][]string `json:"errors,omitzero"`
	// Warnings are codes that do not stop the row (the team import's mobile_invalid).
	Warnings []string `json:"warnings,omitzero"`
}

// Verdicts builds the per-row results of one chunk. A row is OK until a code is failed on it.
// It is not safe for concurrent use; one handler call owns it.
type Verdicts struct {
	rows   []RowResult
	failed int
}

// NewVerdicts is the verdicts of a chunk of n rows, every row OK.
func NewVerdicts(n int) *Verdicts {
	rows := make([]RowResult, n)
	for i := range rows {
		rows[i] = RowResult{Index: i, OK: true}
	}
	return &Verdicts{rows: rows}
}

// Fail records code against field on row index; the same code on the same field counts once.
func (v *Verdicts) Fail(index int, field, code string) {
	row := &v.rows[index]
	if row.OK {
		row.OK = false
		v.failed++
	}
	if row.Errors == nil {
		row.Errors = map[string][]string{}
	}
	if !slices.Contains(row.Errors[field], code) {
		row.Errors[field] = append(row.Errors[field], code)
	}
}

// Warn records a warning code on row index; the same code counts once.
func (v *Verdicts) Warn(index int, code string) {
	row := &v.rows[index]
	if !slices.Contains(row.Warnings, code) {
		row.Warnings = append(row.Warnings, code)
	}
}

// Created records the id of the record row index created.
func (v *Verdicts) Created(index int, id string) { v.rows[index].ID = id }

// Failed reports whether row index has an error.
func (v *Verdicts) Failed(index int) bool { return !v.rows[index].OK }

// OK reports whether no row has an error: the chunk may commit.
func (v *Verdicts) OK() bool { return v.failed == 0 }

// FailedCount is how many rows have an error.
func (v *Verdicts) FailedCount() int { return v.failed }

// Results is the verdict of every row, in row order. It is the Verdicts' own slice, not a copy:
// call it once the chunk is judged, and record nothing (Fail, Warn, Created) after it.
func (v *Verdicts) Results() []RowResult { return v.rows }
