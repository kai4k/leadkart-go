// Package subscribers holds the imports module's inbound event handlers (TDL ports): the chunk events
// of each kind's module, recorded on the import log: Identity's team import and Purchase's supplier
// import; a later kind adds its handlers here.
package subscribers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
)

// HandlerMembersImported is the CI-stable handler name. DO NOT rename.
const HandlerMembersImported = "imports.subscribers.MembersImported"

// HandlerMemberImportRefused is the CI-stable handler name. DO NOT rename.
const HandlerMemberImportRefused = "imports.subscribers.MemberImportRefused"

// arch-test:idempotency-via-natural-key-precheck — dedup happens one call-frame down: command.RecordChunkHandler.Handle inserts the chunk id into imports.import_chunks (primary key, ON CONFLICT DO NOTHING) in the same tenant transaction as the line, and records nothing when the id is already there; a refused chunk retried under the same X-Command-Id carries the same id (bulkimport.RefusalChunkID), so it counts once too.

// IdentityChunksSubscriber records Identity's team-import chunks on the import log:
// identity.members_imported.v1 (a committed chunk) and identity.member_import_refused.v1 (a chunk
// refused whole).
type IdentityChunksSubscriber struct {
	record command.RecordChunkHandler
	log    *slog.Logger
}

// NewIdentityChunksSubscriber wires the subscriber. log is required.
func NewIdentityChunksSubscriber(record command.RecordChunkHandler, log *slog.Logger) *IdentityChunksSubscriber {
	if log == nil {
		panic("imports subscribers: NewIdentityChunksSubscriber log required")
	}
	return &IdentityChunksSubscriber{record: record, log: log}
}

// HandleMembersImported is the typed cqrs handler for `identity.members_imported.v1`.
func (s *IdentityChunksSubscriber) HandleMembersImported(ctx context.Context, evt *identityevents.MembersImportedV1) error {
	return recordChunk(ctx, s.record, s.log, evt.ChunkFacts, evt.TenantIDClaim, true)
}

// HandleMemberImportRefused is the typed cqrs handler for `identity.member_import_refused.v1`.
func (s *IdentityChunksSubscriber) HandleMemberImportRefused(ctx context.Context, evt *identityevents.MemberImportRefusedV1) error {
	return recordChunk(ctx, s.record, s.log, evt.ChunkFacts, evt.TenantIDClaim, false)
}

// recordChunk records one chunk of any kind on the import log. The tenant comes from the message
// ENVELOPE (stamped by the outbox from the writing tenant); a payload naming another tenant, or a chunk
// the log cannot record, is refused for good (retrying cannot change it) and dead-lettered, never
// recorded.
func recordChunk(ctx context.Context, record command.RecordChunkHandler, log *slog.Logger, f bulkimport.ChunkFacts, payloadTenant uuid.UUID, committed bool) error {
	envelope, ok := tenancy.FromContext(ctx)
	if !ok || envelope.String() != payloadTenant.String() {
		return messaging.NonRetryable(fmt.Errorf("imports: envelope tenant %q does not match payload tenant %s", envelope, payloadTenant))
	}
	err := record.Handle(ctx, command.ChunkOutcome{Facts: f, TenantID: tenant.ID(payloadTenant.String()), Committed: committed})
	switch {
	case err == nil:
	case errors.Is(err, command.ErrMalformedChunk):
		return messaging.NonRetryable(fmt.Errorf("imports: %w", err))
	default:
		return fmt.Errorf("imports: record chunk: %w", err)
	}
	log.InfoContext(ctx, "imports: chunk recorded", "tenant_id", payloadTenant.String(), "import_id", f.ImportID.String(),
		"chunk_id", f.ChunkID.String(), "kind", string(f.Kind), "committed", committed)
	return nil
}
