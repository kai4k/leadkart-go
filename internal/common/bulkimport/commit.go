package bulkimport

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// Commit runs a commit's ledger tail, the same for every per-row kind (ADR 0081), inside the
// transaction on ctx: the created rows claim their keys and the to-fix rows are held in the Import
// inbox (holds; never on a retry: the row is in the inbox already). It answers the facts the chunk's
// one event carries: the rows' tally, Failed the rows new to the inbox (0 on a retry). A key another
// commit claimed meanwhile is the ledger's [ErrConflict].
//
// Deleted by Task X3: Commit is the ledger tail of the source-key ledger; [ChunkFactsOf] replaces its
// tally (design 2026-12-12 §4.9). New code does not use it.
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
