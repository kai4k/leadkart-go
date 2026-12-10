package bulkimport

import (
	"errors"
	"strings"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/textlimit"
)

// FieldSourceKey is the source key's member on every per-row kind's row (workbook v1).
const FieldSourceKey = "source_key"

// defaultLabelField is the name cell's member when the row does not name its own.
const defaultLabelField = "name"

// Keyed is a per-row kind's row as [Triage] sees it.
type Keyed interface {
	// SourceKey is the row's source key, as sent (Go compares keys exactly).
	SourceKey() string
	// Label is the name column's value.
	Label() string
}

// LabelFielder is implemented by a row whose name column's member is not "name" (batches:
// batch_number); [Triage] names that member in a required reason.
type LabelFielder interface {
	LabelField() string
}

// Triage applies the spec's row rules 1 to 3, in order, to a chunk's rows:
//
//  1. an empty source key or name cell, or a key no ledger can hold ([SourceKeyCode]: over
//     [MaxSourceKeyRunes] runes, or holding U+0000), is to fix;
//  2. a key on an earlier row of the chunk, claimed by this import already (an earlier chunk) or
//     in assumed (a dry run's earlier chunks) is to fix, duplicate_in_workbook: the first row wins;
//  3. a key an earlier import claimed is already there, with its record.
//
// known is what the ledger knows of the chunk's keys ([Ledger.Known]); assumed is the request's
// assume_keys of kind. A row Triage leaves with State "" is the kind's to decide (rules 4 to 7).
func Triage[R Keyed](kind Kind, importID uuid.UUID, rows []R, known map[string]Known, assumed []string) []Landed {
	out := make([]Landed, len(rows))
	seen := make(map[string]bool, len(rows)+len(assumed))
	for _, k := range assumed {
		seen[k] = true
	}
	for i, row := range rows {
		key := row.SourceKey()
		l := Landed{Index: i, SourceKey: key}
		var reasons []Reason
		if code := SourceKeyCode(key); code != "" {
			reasons = append(reasons, Reason{Code: code, Field: FieldSourceKey})
		}
		if strings.TrimSpace(row.Label()) == "" {
			reasons = append(reasons, Reason{Code: CodeRequired, Field: labelField(row)})
		}
		k, claimed := known[key]
		switch {
		case len(reasons) > 0:
			l.State, l.Reasons = StateToFix, reasons
		case seen[key] || (claimed && k.ImportID == importID):
			l.State, l.Reasons = StateToFix, []Reason{{Code: CodeDuplicateInWorkbook, Ref: &Ref{Kind: kind, SourceKey: key}}}
		case claimed:
			seen[key] = true
			l.State, l.ID = StateAlreadyThere, k.RecordID
		default:
			seen[key] = true
		}
		out[i] = l
	}
	return out
}

func labelField(row any) string {
	if f, ok := row.(LabelFielder); ok {
		return f.LabelField()
	}
	return defaultLabelField
}

// Parents are the source keys of one parent kind that a chunk's rows link to (rule 5).
type Parents struct {
	// Resolved maps a parent's key to its record id ([Ledger.Known]).
	Resolved map[string]string
	// Assumed are keys the dry run takes as landed (the request's assume_keys of the parent kind).
	Assumed map[string]bool
}

// Link resolves ref: its record id; "" with no reason when the dry run assumes it; a to-fix reason
// with [SourceKeyCode]'s code (the caller names the link field) when no ledger can hold its key, as
// no claim could ever end the wait; otherwise a waiting_for reason naming it (a parent missing, or
// still to fix in the inbox: both wait).
func (p Parents) Link(ref Ref) (recordID string, reason *Reason) {
	if code := SourceKeyCode(ref.SourceKey); code != "" {
		return "", &Reason{Code: code}
	}
	if id, ok := p.Resolved[ref.SourceKey]; ok {
		return id, nil
	}
	if p.Assumed[ref.SourceKey] {
		return "", nil
	}
	return "", &Reason{Code: CodeWaitingFor, Ref: &ref}
}

// Tally counts the rows in each state; a row with no state counts nowhere.
func Tally(rows []Landed) (created, incomplete, alreadyThere, toFix int) {
	for _, r := range rows {
		switch r.State {
		case StateCreated:
			created++
		case StateIncomplete:
			incomplete++
		case StateAlreadyThere:
			alreadyThere++
		case StateToFix:
			toFix++
		}
	}
	return created, incomplete, alreadyThere, toFix
}

// WaitingFor is the parent a to-fix row's reasons wait for (a copy of the first waiting_for
// reason's ref: the inbox's [Held.WaitingFor]), nil when it waits for none.
func WaitingFor(reasons []Reason) *Ref {
	for _, r := range reasons {
		if r.Code == CodeWaitingFor && r.Ref != nil {
			ref := *r.Ref
			return &ref
		}
	}
	return nil
}

// TextReason is the to-fix reason of a text cell over maxChars characters ([CodeTooLong]) or holding
// a character no text column holds ([CodeInvalidCharacters]); bad is false when the text is fine.
func TextReason(field, v string, maxChars int) (reason Reason, bad bool) {
	err := textlimit.Chars(field, v, maxChars)
	switch {
	case err == nil:
		return Reason{}, false
	case errors.Is(err, textlimit.ErrInvalidCharacters):
		return Reason{Code: CodeInvalidCharacters, Field: field}, true
	default:
		return Reason{Code: CodeTooLong, Field: field}, true
	}
}

// TriageImport is the import [Triage] tells a repeat in the workbook by: the chunk's own, or none on a
// retry from the Import inbox. A retried row's import held it; a key that import claimed since (another
// row of it) is already there, not a repeat (ADR 0081: the inbox answers such a row already_there).
func TriageImport(importID uuid.UUID, retry bool) uuid.UUID {
	if retry {
		return uuid.Nil
	}
	return importID
}
