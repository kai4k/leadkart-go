package bulkimport

import (
	"time"

	"github.com/google/uuid"
)

// ChunkFacts is what every chunk event carries, whatever the kind: the import log reads it to
// keep one line per import (who, which file, how many created and failed, finished or not).
type ChunkFacts struct {
	// ImportID is the browser's id of the import.
	ImportID uuid.UUID `json:"import_id"`
	// ChunkID tells the chunks of one import apart (and a replayed event from a new chunk).
	ChunkID uuid.UUID `json:"chunk_id"`
	// Kind is what the import creates.
	Kind Kind `json:"kind"`
	// FileName is the trimmed name of the file the rows came from.
	FileName string `json:"file_name"`
	// ActorMembershipID is the importing member of the company; zero for LeadKart staff.
	ActorMembershipID uuid.UUID `json:"actor_membership_id,omitzero"`
	// OperatorPersonID is the LeadKart staff person importing inside operator scope; zero
	// for a member of the company.
	OperatorPersonID uuid.UUID `json:"operator_person_id,omitzero"`
	// Created is how many records the chunk created.
	Created int `json:"created"`
	// Failed is how many rows failed (a refused chunk: created is 0).
	Failed int `json:"failed"`
	// LastChunk marks the import's final chunk.
	LastChunk bool `json:"last_chunk"`
	// At is when the chunk committed or was refused, UTC.
	At time.Time `json:"occurred_at_utc"`
}
