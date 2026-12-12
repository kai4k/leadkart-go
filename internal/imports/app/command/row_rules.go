package command

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

// The rules an inbox row's change obeys, shared by the edit and the dismissal.

// mayChange refuses a change to a row the caller may not see (its kind is not theirs to import), a
// closed row, and a row whose version moved on since the caller read it.
func mayChange(r *inbox.Row, may func(bulkimport.Kind) bool, version int64) error {
	kind, ok := bulkimport.ParseKind(r.Kind())
	switch {
	case !ok || !kind.LandsPerRow() || may == nil || !may(kind):
		return inbox.ErrNotFound
	case r.Status() != inbox.StatusOpen:
		return fmt.Errorf("%w: %s", inbox.ErrClosed, r.Status())
	case int64(r.Version()) != version:
		return inbox.ErrVersionConflict
	}
	return nil
}

// editedPayload reads an edited payload: one JSON object, no U+0000 anywhere (no Postgres jsonb value
// holds it), and a source_key member that keeps the row's key, or, on a row held without one, names a
// key a ledger can hold ([bulkimport.SourceKeyCode]). It answers the canonical payload, its
// fingerprint and the key.
func editedPayload(r *inbox.Row, raw json.RawMessage) (payload, fingerprint []byte, key string, err error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var obj map[string]any
	if derr := dec.Decode(&obj); derr != nil || obj == nil || dec.More() {
		return nil, nil, "", &PayloadError{Field: FieldPayload, Code: bulkimport.CodeInvalid}
	}
	for _, f := range bulkimport.WithoutNUL(obj) { // the key's own U+0000 is SourceKeyCode's, below
		if f == bulkimport.FieldSourceKey {
			continue
		}
		if f = strings.ReplaceAll(f, "\x00", ""); f == "" { // an answer never quotes U+0000
			f = FieldPayload
		}
		return nil, nil, "", &PayloadError{Field: f, Code: bulkimport.CodeInvalidCharacters}
	}
	var keyed struct {
		Key *string `json:"source_key"`
	}
	if jerr := json.Unmarshal(raw, &keyed); jerr != nil {
		return nil, nil, "", &PayloadError{Field: bulkimport.FieldSourceKey, Code: bulkimport.CodeInvalid}
	}
	if keyed.Key != nil {
		key = *keyed.Key
	}
	switch {
	case r.SourceKey() != "" && key != r.SourceKey():
		return nil, nil, "", &PayloadError{Field: bulkimport.FieldSourceKey, Code: CodeNotEditable}
	case bulkimport.SourceKeyCode(key) != "":
		return nil, nil, "", &PayloadError{Field: bulkimport.FieldSourceKey, Code: bulkimport.SourceKeyCode(key)}
	}
	payload, fingerprint, err = canonicalPayload(raw)
	if err != nil {
		return nil, nil, "", &PayloadError{Field: FieldPayload, Code: bulkimport.CodeInvalid}
	}
	return payload, fingerprint, key, nil
}
