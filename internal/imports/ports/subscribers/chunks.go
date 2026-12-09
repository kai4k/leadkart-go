package subscribers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
)

// arch-test:idempotency-via-natural-key-precheck — dedup happens one call-frame down: command.RecordChunkHandler.Handle inserts the chunk id into imports.import_chunks (primary key, ON CONFLICT DO NOTHING) in the same tenant transaction as the line, and records nothing when the id is already there.

// chunkRecorder records one kind's chunk events on the import log; every kind's subscriber holds one.
type chunkRecorder struct {
	record command.RecordChunkHandler
	log    *slog.Logger
}

// chunk records one chunk. The tenant comes from the message ENVELOPE (stamped by the outbox from the
// writing tenant); a payload naming another tenant, or a chunk the log cannot record, is refused for
// good (retrying cannot change it) and dead-lettered, never recorded.
func (s chunkRecorder) chunk(ctx context.Context, f bulkimport.ChunkFacts, payloadTenant string, committed bool) error {
	envelope, ok := tenancy.FromContext(ctx)
	if !ok || envelope.String() != payloadTenant {
		return messaging.NonRetryable(fmt.Errorf("imports: envelope tenant %q does not match payload tenant %s", envelope, payloadTenant))
	}
	err := s.record.Handle(ctx, command.ChunkOutcome{Facts: f, TenantID: tenant.ID(payloadTenant), Committed: committed})
	switch {
	case err == nil:
	case errors.Is(err, command.ErrMalformedChunk):
		return messaging.NonRetryable(fmt.Errorf("imports: %w", err))
	default:
		return fmt.Errorf("imports: record chunk: %w", err)
	}
	s.log.InfoContext(ctx, "imports: chunk recorded", "tenant_id", payloadTenant, "import_id", f.ImportID.String(),
		"chunk_id", f.ChunkID.String(), "kind", string(f.Kind), "committed", committed)
	return nil
}
