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
	// Created is how many records the chunk created. For a per-row kind it counts the created and
	// the incomplete rows.
	Created int `json:"created"`
	// Incomplete is how many of Created are incomplete (a per-row kind).
	Incomplete int `json:"incomplete,omitzero"`
	// AlreadyThere is how many rows were already there (a per-row kind).
	AlreadyThere int `json:"already_there,omitzero"`
	// Failed is how many rows failed: a refused chunk's rows (created is 0), or a per-row kind's
	// to-fix rows new to the inbox (a twin refreshed there is not counted again).
	Failed int `json:"failed"`
	// Retry marks a retry from the Import inbox: its Created and AlreadyThere rows left the inbox,
	// so the import log moves them out of failed; it carries Failed 0 and never moves the status.
	Retry bool `json:"retry,omitzero"`
	// LastChunk marks the import's final chunk.
	LastChunk bool `json:"last_chunk"`
	// At is when the chunk committed or was refused, UTC.
	At time.Time `json:"occurred_at_utc"`
}

// refusalNamespace is the UUIDv5 namespace of refusal chunk ids (fixed; never change it: a change
// would make a retry after a deploy a new chunk to the import log).
var refusalNamespace = uuid.MustParse("6b3f6a52-58c4-4f38-9d0c-6e2f1d3c8a71")

// RefusalChunkID is the chunk id a REFUSED commit carries when the request named an X-Command-Id:
// derived from the company, the import and the command, so a refused chunk retried under the same
// command id (the idempotency middleware replays only 2xx answers, so the retry runs and is refused
// again) is the same chunk to the import log and counts once. A committed chunk keeps a fresh id:
// its retry is answered from the stored 2xx and emits nothing.
func RefusalChunkID(tenantID, importID, commandID uuid.UUID) uuid.UUID {
	name := make([]byte, 0, 3*len(uuid.UUID{}))
	name = append(name, tenantID[:]...)
	name = append(name, importID[:]...)
	name = append(name, commandID[:]...)
	return uuid.NewSHA1(refusalNamespace, name)
}
