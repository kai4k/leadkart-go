package bulkimport

import "github.com/google/uuid"

// Known is a source key a record already carries: the record and the import that landed it. Each
// owning module reads its own records' keys (design 2026-12-12 §4.2.3) and judges the rows of a chunk
// against them ([Triage]).
type Known struct {
	RecordID string
	ImportID uuid.UUID
}
