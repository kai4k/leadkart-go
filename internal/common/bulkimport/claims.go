package bulkimport

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Claim is a landed row's key on its record (design 2026-12-12 §4.2.1): the inbox resolves the open
// rows of the key with the record, and reads whether it landed incomplete.
type Claim struct {
	SourceKey  string `json:"source_key"`
	RecordID   string `json:"record_id"`
	Incomplete bool   `json:"incomplete,omitzero"`
}

// Held is a to-fix row as the inbox keeps it: a copy of the row's payload (its JSON as sent), its
// reasons and the parent it waits for, if any.
type Held struct {
	SourceKey  string          `json:"source_key"`
	Payload    json.RawMessage `json:"payload"`
	Reasons    []Reason        `json:"reasons,omitzero"`
	WaitingFor *Ref            `json:"waiting_for,omitzero"`
}

// Chunk names a commit's chunk for its event: the company, the author, the import, the kind and the
// file, whether it is a retry from the Import inbox (and the kinds its cascade may release) or the
// import's last chunk.
type Chunk struct {
	Tenant       tenancy.ID
	Actor        Actor
	ImportID     uuid.UUID
	Kind         Kind
	FileName     string
	Retry        bool
	CascadeKinds []Kind
	LastChunk    bool
}

// ChunkFactsOf is the facts a commit's one chunk event carries (design 2026-12-12 §4.2.3), the same
// for every per-row kind: the rows' tally, a claim per created or incomplete row, the to-fix rows to
// hold (holds; none on a retry: its rows are in the inbox already, and Failed is then 0), the retried
// rows' outcomes and the kinds the retry's cascade may release.
func ChunkFactsOf(c Chunk, rows []Landed, holds []Held, retried []RetriedRow, chunkID uuid.UUID, at time.Time) ChunkFacts {
	if c.Retry {
		holds = nil
	}
	created, incomplete, alreadyThere, _ := Tally(rows)
	var claims []Claim
	for _, r := range rows {
		if r.State == StateCreated || r.State == StateIncomplete {
			claims = append(claims, Claim{SourceKey: r.SourceKey, RecordID: r.ID, Incomplete: r.State == StateIncomplete})
		}
	}
	return ChunkFacts{
		ImportID: c.ImportID, ChunkID: chunkID, Kind: c.Kind, FileName: c.FileName,
		ActorMembershipID: c.Actor.MembershipID, OperatorPersonID: c.Actor.OperatorPersonID,
		Created: created + incomplete, Incomplete: incomplete, AlreadyThere: alreadyThere, Failed: len(holds),
		Retry: c.Retry, LastChunk: c.LastChunk, At: at.UTC(),
		Claims: claims, Holds: holds, Retried: retried, CascadeKinds: c.CascadeKinds,
	}
}

// ForDryRun drops the ids a dry run minted from its rows: it created nothing. An already-there row
// keeps its record's id.
func ForDryRun(rows []Landed) {
	for i := range rows {
		if rows[i].State != StateAlreadyThere {
			rows[i].ID = ""
		}
	}
}
