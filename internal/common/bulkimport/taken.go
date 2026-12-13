package bulkimport

import (
	"strconv"
	"strings"
)

// MaxAssumeTaken is the most values one request's assume_taken carries: one per row of a full chunk, as a
// row takes at most one unique value (a customer its phone, a supplier its GSTIN, a product its SKU, a
// batch its number under its product, an opening bill or difference its natural key).
const MaxAssumeTaken = MaxRows

// TakenValue is a unique value a row takes (rule 4), as an answer's takes and a request's assume_taken
// carry it: the field a clash names and the parts the kind compares, each part quoted, so no other field
// or split of the parts gives the same string. A client sends it back as it came and never reads it.
func TakenValue(field string, parts ...string) string {
	var b strings.Builder
	b.WriteString(field)
	b.WriteByte(':')
	for i, p := range parts {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.Quote(p))
	}
	return b.String()
}

// Taken is what the earlier chunks of an import took, as rule 4 reads it: a request's assume_taken, each
// value with the source key of the row that took it first. The zero Taken names none (a retry, or a
// client that sends none).
type Taken struct {
	dryRun bool
	by     map[string]string
}

// NewTaken is the assume_taken of a dry run or a commit.
func NewTaken(dryRun bool, assumed map[string]string) Taken {
	return Taken{dryRun: dryRun, by: assumed}
}

// First is the row of an earlier chunk that took value: the in-workbook first a clash names (its ref, as a
// repeat inside the chunk names the earlier row), nil when there is none to name. A dry run landed
// nothing, so the earlier row stands for the record it would land and value clashes. A commit sees what
// the earlier chunks landed, so the record decides: the earlier row is named only beside the record that
// holds value (held).
func (t Taken) First(kind Kind, value string, held bool) *Ref {
	key, ok := t.by[value]
	if !ok || (!t.dryRun && !held) {
		return nil
	}
	return &Ref{Kind: kind, SourceKey: key}
}
