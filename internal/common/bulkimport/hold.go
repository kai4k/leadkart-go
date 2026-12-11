package bulkimport

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
)

// HeldPayload is a to-fix row's [Held.Payload], marshalled once, and an invalid_characters note, never
// quoted, on each member holding U+0000 (in its name or its value): the inbox's hold removes every one
// ([Held.WithoutNUL]; no Postgres jsonb value holds it), and the kind answers the notes on the row.
func HeldPayload(row any) (json.RawMessage, []completeness.Note, error) {
	payload, err := json.Marshal(row)
	if err != nil {
		return nil, nil, fmt.Errorf("bulkimport: held payload: %w", err)
	}
	if !bytes.Contains(payload, []byte(`\u0000`)) { // json.Marshal writes every U+0000 so
		return payload, nil, nil
	}
	obj, err := decodeObject(payload)
	if err != nil {
		return nil, nil, fmt.Errorf("bulkimport: held payload: %w", err)
	}
	var notes []completeness.Note
	for _, f := range WithoutNUL(obj) { // a decoded copy: the payload stays as marshalled
		notes = append(notes, completeness.Note{Field: f, Code: completeness.NoteInvalidCharacters})
	}
	return payload, notes, nil
}

// WithoutNUL is h as the Import inbox stores it, U+0000 removed from everything the hold writes
// (Postgres text and jsonb hold none): the payload's values and member names, the reasons' strings. A
// wait on a parent key no ledger holds ([SourceKeyCode]) waits on nothing: stripping it would wait on
// another parent. The row's own key is the hold's to judge (held with no key). h is not changed.
func (h Held) WithoutNUL() (Held, error) {
	if bytes.Contains(h.Payload, []byte(`\u0000`)) {
		obj, err := decodeObject(h.Payload)
		if err != nil {
			return Held{}, fmt.Errorf("bulkimport: held row: %w", err)
		}
		WithoutNUL(obj)
		if h.Payload, err = json.Marshal(obj); err != nil {
			return Held{}, fmt.Errorf("bulkimport: held row: %w", err)
		}
	}
	if h.Reasons != nil {
		rs := make([]Reason, len(h.Reasons))
		for i, r := range h.Reasons {
			rs[i] = Reason{Code: withoutNUL(r.Code), Field: withoutNUL(r.Field), RecordID: withoutNUL(r.RecordID), Ref: refWithoutNUL(r.Ref)}
		}
		h.Reasons = rs
	}
	if h.WaitingFor != nil {
		if SourceKeyCode(h.WaitingFor.SourceKey) != "" {
			h.WaitingFor = nil
		} else {
			h.WaitingFor = refWithoutNUL(h.WaitingFor)
		}
	}
	return h, nil
}

// WithoutNUL removes every U+0000 from a decoded JSON object, its member names and its values, nested
// ones included, and answers the members (as named before) that held one, sorted.
func WithoutNUL(obj map[string]any) []string {
	var fields []string
	for k, v := range obj {
		nv, changed := valueWithoutNUL(v)
		nk := withoutNUL(k)
		if nk != k {
			delete(obj, k) // a member added while ranging holds no NUL: a visit leaves it as it is
			changed = true
		}
		if changed {
			obj[nk] = nv
			fields = append(fields, k)
		}
	}
	slices.Sort(fields)
	return fields
}

func valueWithoutNUL(v any) (any, bool) {
	switch t := v.(type) {
	case string:
		s := withoutNUL(t)
		return s, s != t
	case []any:
		changed := false
		for i, e := range t {
			if ne, c := valueWithoutNUL(e); c {
				t[i], changed = ne, true
			}
		}
		return t, changed
	case map[string]any:
		return t, len(WithoutNUL(t)) > 0
	}
	return v, false
}

// withoutNUL is s without U+0000.
func withoutNUL(s string) string {
	if textlimit.NoNUL("", s) == nil {
		return s
	}
	return strings.ReplaceAll(s, "\x00", "")
}

func refWithoutNUL(r *Ref) *Ref {
	if r == nil {
		return nil
	}
	return &Ref{Kind: Kind(withoutNUL(string(r.Kind))), SourceKey: withoutNUL(r.SourceKey)}
}

// decodeObject decodes one JSON object, numbers kept as sent.
func decodeObject(payload []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return nil, errors.New("the row is not a JSON object")
	}
	return obj, nil
}
