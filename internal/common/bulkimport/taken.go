package bulkimport

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

// MaxAssumeTaken is the most values one request's assume_taken carries: one per row of a full chunk, as a
// row takes at most one unique value (a customer its phone, a supplier its GSTIN, a product its SKU, a
// batch its number under its product, an opening bill or difference its natural key).
const MaxAssumeTaken = MaxRows

// MaxTakenValueBytes is the longest value assume_taken may carry: a value has at most four parts (a bill's
// party key, kind, number and date) of at most [MaxSourceKeyRunes] runes, each rune quoted in at most 10
// bytes ([TakenValue]), so 8 KiB holds any value a row takes.
const MaxTakenValueBytes = 8 << 10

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
	// landed is, on a commit, the record THIS import landed under each claimed key ([Taken.Confirm]).
	landed map[string]string
}

// NewTaken is the assume_taken of a dry run or a commit.
func NewTaken(dryRun bool, assumed map[string]string) Taken {
	return Taken{dryRun: dryRun, by: assumed}
}

// Confirm is the commit's check of the client's claims: known reads the kind's records by the claimed
// source keys (rule 3's lookup), and a claim stands only for the record this import (importID) landed under
// that key. A dry run reads nothing (its claims stand for records it never lands), nor does a request
// without assume_taken. A commit whose claims were never confirmed names no earlier row.
func (t Taken) Confirm(ctx context.Context, importID uuid.UUID, known func(context.Context, []string) (map[string]Known, error)) (Taken, error) {
	if t.dryRun || len(t.by) == 0 {
		return t, nil
	}
	seen := make(map[string]struct{}, len(t.by))
	keys := make([]string, 0, len(t.by))
	for _, k := range t.by {
		if _, ok := seen[k]; !ok {
			seen[k] = struct{}{}
			keys = append(keys, k)
		}
	}
	got, err := known(ctx, keys)
	if err != nil {
		return Taken{}, fmt.Errorf("bulk import: the rows assume_taken names: %w", err)
	}
	t.landed = make(map[string]string, len(got))
	for k, r := range got {
		if r.ImportID == importID && r.RecordID != "" {
			t.landed[k] = r.RecordID
		}
	}
	return t, nil
}

// First is the row of an earlier chunk that took value: the in-workbook first a clash names (its ref, as a
// repeat inside the chunk names the earlier row), nil when there is none to name. A dry run landed
// nothing, so the earlier row stands for the record it would land and value clashes. A commit sees what
// the earlier chunks landed, so the record decides: the earlier row is named only when holder, the record
// that holds value ("" for none), is the one this import landed under the claimed key ([Taken.Confirm]).
// A claim against a record another import or a person made names nothing: the clash is with the record.
func (t Taken) First(kind Kind, value, holder string) *Ref {
	key, ok := t.by[value]
	if !ok || (!t.dryRun && (holder == "" || t.landed[key] != holder)) {
		return nil
	}
	return &Ref{Kind: kind, SourceKey: key}
}
