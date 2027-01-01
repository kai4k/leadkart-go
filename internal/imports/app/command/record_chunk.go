// Package command holds the import log's one command: record a chunk's outcome.
package command

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/integrationevents"
)

// ErrMalformedChunk is returned for a chunk event the log cannot record (no tenant, no import or
// chunk id, a kind outside the closed list, counts that contradict the outcome). Retrying it cannot
// help; the subscriber refuses it for good.
var ErrMalformedChunk = errors.New("imports: malformed chunk event")

// ChunkOutcome is one chunk event of any kind's module: its facts, the company it ran in (from
// the event; the subscriber has checked it against the envelope) and whether it committed.
type ChunkOutcome struct {
	Facts     bulkimport.ChunkFacts
	TenantID  tenancy.ID
	Committed bool
}

// RecordChunkHandler records a chunk on its import's line. The ledger row and the line are one
// tenant unit of work: the first chunk creates the line, a chunk already in the ledger is a no-op
// (events arrive at least once; a retried refusal carries the same chunk id), every other chunk is
// added by [importlog.Entry.Record]. It runs in the caller's tenant transaction (the adapters join
// it): the subscriber's, which also applies the chunk to the inbox, so the log, the chunk ledger and
// the inbox advance together.
type RecordChunkHandler struct {
	ledger  importlog.ChunkLedger
	entries importlog.Repository
	outbox  OutboxEnqueuer
}

// NewRecordChunkHandler wires the handler.
func NewRecordChunkHandler(ledger importlog.ChunkLedger, entries importlog.Repository, outbox OutboxEnqueuer) RecordChunkHandler {
	if ledger == nil || entries == nil || outbox == nil {
		panic("imports command: NewRecordChunkHandler ledger, entries and outbox required")
	}
	return RecordChunkHandler{ledger: ledger, entries: entries, outbox: outbox}
}

// Handle records o once. A malformed outcome is [ErrMalformedChunk] before anything is written.
func (h RecordChunkHandler) Handle(ctx context.Context, o ChunkOutcome) error {
	f := o.Facts
	id := importlog.ID(f.ImportID.String())
	kind, known := bulkimport.ParseKind(string(f.Kind))
	chunk := importlog.Chunk{ID: f.ChunkID.String(), Committed: o.Committed, Created: f.Created, Incomplete: f.Incomplete,
		AlreadyThere: f.AlreadyThere, Failed: f.Failed, Retry: f.Retry, Last: f.LastChunk, At: f.At}
	switch {
	case o.TenantID.IsZero() || f.ImportID == uuid.Nil || f.ChunkID == uuid.Nil:
		return fmt.Errorf("%w: tenant, import and chunk ids required", ErrMalformedChunk)
	case !known:
		return fmt.Errorf("%w: kind %q is not an import kind", ErrMalformedChunk, f.Kind)
	}
	if err := chunk.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrMalformedChunk, err)
	}
	added, err := h.ledger.Add(ctx, o.TenantID, id, chunk)
	if err != nil || !added {
		return err
	}
	if err := h.record(ctx, o, id, string(kind), chunk); err != nil {
		return err
	}
	if !chunk.Committed || !chunk.Last || chunk.Retry {
		return nil
	}
	tenant, err := uuid.Parse(o.TenantID.String())
	if err != nil {
		return fmt.Errorf("%w: tenant %q is not a uuid", ErrMalformedChunk, o.TenantID)
	}
	return h.outbox.EnqueueInTx(ctx, integrationevents.ImportFinishedV1{TenantIDClaim: tenant, ImportID: f.ImportID,
		Kind: string(kind), FileName: f.FileName, ActorMembershipID: f.ActorMembershipID, OccurredAtUTC: f.At})
}

// record adds the chunk to its import's line, opening the line on the first.
func (h RecordChunkHandler) record(ctx context.Context, o ChunkOutcome, id importlog.ID, kind string, chunk importlog.Chunk) error {
	f := o.Facts
	err := h.entries.UpdateByID(ctx, o.TenantID, id, func(e *importlog.Entry) (bool, error) {
		e.Record(chunk)
		return true, nil
	})
	if !errors.Is(err, importlog.ErrNotFound) {
		return err
	}
	e, err := importlog.New(o.TenantID, id, kind, f.FileName, logActor(f.ActorMembershipID, f.OperatorPersonID), chunk)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrMalformedChunk, err)
	}
	return h.entries.Add(ctx, e)
}

// logActor is who ran or landed an import: a member of the company, or LeadKart staff (uuid.Nil
// for the one not set).
func logActor(membershipID, operatorPersonID uuid.UUID) importlog.Actor {
	var a importlog.Actor
	if membershipID != uuid.Nil {
		a.MembershipID = memberid.ID(membershipID.String())
	}
	if operatorPersonID != uuid.Nil {
		a.OperatorPersonID = importlog.PersonID(operatorPersonID.String())
	}
	return a
}
