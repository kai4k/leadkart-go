package bulkimport

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
)

// SourceKeyCode is the reason code of a source key no ledger can hold, or "" for one it can: blank
// ([CodeRequired]), over [MaxSourceKeyRunes] runes ([CodeTooLong]), or holding U+0000, which no
// Postgres text value can hold ([CodeInvalidCharacters]). [Triage] refuses such a key as the row's
// own problem; the ledger never reads or stores one.
func SourceKeyCode(key string) string {
	switch {
	case strings.TrimSpace(key) == "":
		return CodeRequired
	case utf8.RuneCountInString(key) > MaxSourceKeyRunes:
		return CodeTooLong
	case strings.IndexByte(key, 0) >= 0:
		return CodeInvalidCharacters
	}
	return ""
}

// HeldPayload is a to-fix row as the Import inbox keeps it ([Held.Payload]): its JSON object, with
// every U+0000 removed (no Postgres jsonb value holds one), and an invalid_characters note, never
// quoted, on each member that lost one, which the kind answers on the row. A row without one is kept
// exactly as marshalled.
func HeldPayload(row any) (json.RawMessage, []completeness.Note, error) {
	payload, err := json.Marshal(row)
	if err != nil {
		return nil, nil, fmt.Errorf("bulkimport: held payload: %w", err)
	}
	if !bytes.Contains(payload, []byte(`\u0000`)) {
		return payload, nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return nil, nil, fmt.Errorf("bulkimport: held payload: the row is not a JSON object")
	}
	fields := WithoutNUL(obj)
	if len(fields) == 0 {
		return payload, nil, nil // a literal `\u0000` text, escaped: no NUL
	}
	if payload, err = json.Marshal(obj); err != nil {
		return nil, nil, fmt.Errorf("bulkimport: held payload: %w", err)
	}
	notes := make([]completeness.Note, len(fields))
	for i, f := range fields {
		notes[i] = completeness.Note{Field: f, Code: completeness.NoteInvalidCharacters}
	}
	return payload, notes, nil
}

// WithoutNUL removes every U+0000 from the strings of a decoded JSON object, nested values included,
// and answers the object's members that held one, sorted. The inbox's hold applies it to every payload
// it stores, so no kind can hand Postgres a NUL.
func WithoutNUL(obj map[string]any) []string {
	var fields []string
	for k, v := range obj {
		if nv, changed := withoutNUL(v); changed {
			obj[k] = nv
			fields = append(fields, k)
		}
	}
	slices.Sort(fields)
	return fields
}

func withoutNUL(v any) (any, bool) {
	switch t := v.(type) {
	case string:
		if strings.IndexByte(t, 0) < 0 {
			return t, false
		}
		return strings.ReplaceAll(t, "\x00", ""), true
	case []any:
		changed := false
		for i, e := range t {
			if ne, c := withoutNUL(e); c {
				t[i], changed = ne, true
			}
		}
		return t, changed
	case map[string]any:
		return t, len(WithoutNUL(t)) > 0
	}
	return v, false
}
