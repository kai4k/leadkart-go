package bulkimport

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Chunk names a commit's chunk for its ledger step and its event: the company, the author, the import,
// the kind and the file, and whether it is a retry from the Import inbox or the import's last chunk.
type Chunk struct {
	Tenant    tenancy.ID
	Actor     Actor
	ImportID  uuid.UUID
	Kind      Kind
	FileName  string
	Retry     bool
	LastChunk bool
}

// Commit runs a commit's ledger tail, the same for every per-row kind (ADR 0081), inside the
// transaction on ctx: the created rows claim their keys and the to-fix rows are held in the Import
// inbox (holds; never on a retry: the row is in the inbox already). It answers the facts the chunk's
// one event carries: the rows' tally, Failed the rows new to the inbox (0 on a retry). A key another
// commit claimed meanwhile is the ledger's [ErrConflict].
func Commit(ctx context.Context, ledger Ledger, c Chunk, rows []Landed, holds []Held, chunkID uuid.UUID, at time.Time) (ChunkFacts, error) {
	if c.Retry {
		holds = nil
	}
	held, err := ledger.Land(ctx, c.Tenant, c.ImportID, c.Kind, c.Actor, LandingOf(rows, holds))
	if err != nil {
		return ChunkFacts{}, fmt.Errorf("bulkimport: land the chunk: %w", err)
	}
	if c.Retry {
		held = 0
	}
	created, incomplete, alreadyThere, _ := Tally(rows)
	return ChunkFacts{
		ImportID: c.ImportID, ChunkID: chunkID, Kind: c.Kind, FileName: c.FileName,
		ActorMembershipID: c.Actor.MembershipID, OperatorPersonID: c.Actor.OperatorPersonID,
		Created: created + incomplete, Incomplete: incomplete, AlreadyThere: alreadyThere, Failed: held,
		Retry: c.Retry, LastChunk: c.LastChunk, At: at.UTC(),
	}, nil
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
