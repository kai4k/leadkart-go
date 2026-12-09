// Package subscribers holds the imports module's inbound event handlers (TDL ports): the chunk events
// of each kind's module, recorded on the import log: Identity's team import and each workbook kind's
// module (ADR 0081). A later kind adds its subscriber here.
package subscribers

import (
	"context"
	"log/slog"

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
	chunkRecorder
}

// NewIdentityChunksSubscriber wires the subscriber. log is required.
func NewIdentityChunksSubscriber(record command.RecordChunkHandler, log *slog.Logger) *IdentityChunksSubscriber {
	if log == nil {
		panic("imports subscribers: NewIdentityChunksSubscriber log required")
	}
	return &IdentityChunksSubscriber{chunkRecorder{record: record, log: log}}
}

// HandleMembersImported is the typed cqrs handler for `identity.members_imported.v1`.
func (s *IdentityChunksSubscriber) HandleMembersImported(ctx context.Context, evt *identityevents.MembersImportedV1) error {
	return s.chunk(ctx, evt.ChunkFacts, evt.TenantIDClaim.String(), true)
}

// HandleMemberImportRefused is the typed cqrs handler for `identity.member_import_refused.v1`.
func (s *IdentityChunksSubscriber) HandleMemberImportRefused(ctx context.Context, evt *identityevents.MemberImportRefusedV1) error {
	return s.chunk(ctx, evt.ChunkFacts, evt.TenantIDClaim.String(), false)
}
