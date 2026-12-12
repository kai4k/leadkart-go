package subscribers

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
)

// arch-test:idempotency-via-dedup-ledger — every kind's chunk subscriber applies and records its chunk in one tenant transaction (ChunkIngest.chunk): command.ApplyChunkHandler.Handle does nothing for a chunk already in imports.import_chunks, and command.RecordChunkHandler.Handle inserts the chunk id there (primary key, ON CONFLICT DO NOTHING) in the same transaction as the log line and the inbox's writes, which are each idempotent on their own (insert-if-absent, a resolve that is a no-op, a version-guarded update).

// ChunkIngest is what every kind's subscriber hands a chunk event to: the inbox's apply and the import
// log's record (its failed count: the held rows new to the inbox), one tenant transaction, one chunk ledger (design 2026-12-12 §4.2.3). A delivery that
// fails leaves neither; a redelivery after the commit is a no-op for both.
type ChunkIngest struct {
	uow    pg.TenantUnitOfWork
	apply  command.ApplyChunkHandler
	record command.RecordChunkHandler
}

// NewChunkIngest wires the ingest.
func NewChunkIngest(uow pg.TenantUnitOfWork, apply command.ApplyChunkHandler, record command.RecordChunkHandler) ChunkIngest {
	if uow == nil {
		panic("imports subscribers: NewChunkIngest uow required")
	}
	return ChunkIngest{uow: uow, apply: apply, record: record}
}

// chunkRecorder is the part of every kind's subscriber that takes a chunk in.
type chunkRecorder struct {
	ingest ChunkIngest
}

// chunk applies one chunk to the inbox and records it on the import log. The tenant comes from the
// message ENVELOPE (stamped by the outbox from the writing tenant); a payload naming another tenant,
// or a chunk the log cannot record, is refused for good (retrying cannot change it) and
// dead-lettered, never recorded.
func (s chunkRecorder) chunk(ctx context.Context, f bulkimport.ChunkFacts, payloadTenant string, committed bool) error {
	envelope, ok := tenancy.FromContext(ctx)
	if !ok || envelope.String() != payloadTenant {
		return messaging.NonRetryable(fmt.Errorf("imports: envelope tenant %q does not match payload tenant %s", envelope, payloadTenant))
	}
	tid := tenant.ID(payloadTenant)
	err := s.ingest.uow.WithinTenantTx(ctx, payloadTenant, func(ctx context.Context) error {
		held, err := s.ingest.apply.Handle(ctx, command.ApplyChunk{TenantID: tid, Kind: f.Kind, Facts: f})
		if err != nil {
			return err
		}
		if f.Kind.LandsPerRow() && !f.Retry {
			f.Failed = held // the log counts the rows new to the inbox, so its failed never exceeds the inbox's
		}
		return s.ingest.record.Handle(ctx, command.ChunkOutcome{Facts: f, TenantID: tid, Committed: committed})
	})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, command.ErrMalformedChunk):
		return messaging.NonRetryable(fmt.Errorf("imports: %w", err))
	default:
		return fmt.Errorf("imports: apply and record chunk: %w", err)
	}
}
