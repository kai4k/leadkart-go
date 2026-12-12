package bulkimport

import (
	"errors"
	"fmt"

	"github.com/google/uuid"
)

// ErrInvalidOrigin is an origin [NewOrigin] refuses: no import, or a source key no record may carry.
var ErrInvalidOrigin = errors.New("bulkimport: invalid origin")

// Origin is a record's provenance (design 2026-12-12 §4.2.1): the import that landed it and the row's
// source key, carried on the record itself. The record and its claim are one row, so they cannot
// diverge; a record made by hand has none.
type Origin struct {
	ImportID  uuid.UUID `json:"import_id"`
	SourceKey string    `json:"source_key"`
}

// NewOrigin is the origin of a record importID lands from the row keyed key: the import is named, and
// the key is one [SourceKeyCode] accepts (1 to [MaxSourceKeyRunes] runes, not blank, no U+0000). The
// key is kept exactly as sent: Go compares keys exactly.
func NewOrigin(importID uuid.UUID, key string) (Origin, error) {
	if importID == uuid.Nil {
		return Origin{}, fmt.Errorf("%w: no import", ErrInvalidOrigin)
	}
	if code := SourceKeyCode(key); code != "" {
		return Origin{}, fmt.Errorf("%w: source key %s", ErrInvalidOrigin, code)
	}
	return Origin{ImportID: importID, SourceKey: key}, nil
}
