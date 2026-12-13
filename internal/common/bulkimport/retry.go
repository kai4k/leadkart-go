package bulkimport

import (
	"encoding/json"

	"github.com/google/uuid"
)

// RowRef names one held row of the Import inbox at the version the caller read.
type RowRef struct {
	RowID   uuid.UUID `json:"row_id"`
	Version int64     `json:"version"`
}

// RetryOf marks a kind's import command as a retry of held rows (design 2026-12-12 §4.2.3): the rows,
// each at the version read, and the kinds whose rows waiting on the keys it lands may be released
// next (the kinds the caller may import).
type RetryOf struct {
	Rows         []RowRef
	CascadeKinds []Kind
}

// RetriedRow is a retried row's outcome as the chunk event states it: the inbox applies it only at
// the version the retry read (a later edit or dismissal wins).
type RetriedRow struct {
	RowID      uuid.UUID `json:"row_id"`
	Version    int64     `json:"version"`
	State      State     `json:"state"`
	Reasons    []Reason  `json:"reasons,omitzero"`
	WaitingFor *Ref      `json:"waiting_for,omitzero"`
}

// HeldRowView is one held row as the owning module's retry reads it through the imports query port:
// its import, kind, key, payload (the row as sent) and version, and whether it is still open.
type HeldRowView struct {
	RowID     uuid.UUID       `json:"row_id"`
	ImportID  uuid.UUID       `json:"import_id"`
	Kind      Kind            `json:"kind"`
	SourceKey string          `json:"source_key"`
	Payload   json.RawMessage `json:"payload"`
	Version   int64           `json:"version"`
	Open      bool            `json:"open"`
}
