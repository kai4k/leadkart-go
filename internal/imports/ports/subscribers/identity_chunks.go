// Package subscribers holds the imports module's inbound event handlers (TDL ports): the chunk events
// of each kind's module, recorded on the import log: Identity's team import and each workbook kind's
// module (ADR 0081). A later kind adds its subscriber here.
package subscribers

import (
	"context"

	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// HandlerMembersImported is the CI-stable handler name. DO NOT rename.
const HandlerMembersImported = "imports.subscribers.MembersImported"

// HandlerMemberImportRefused is the CI-stable handler name. DO NOT rename.
const HandlerMemberImportRefused = "imports.subscribers.MemberImportRefused"

// arch-test:idempotency-via-dedup-ledger — apply and record share one tenant transaction and the chunk ledger (imports.import_chunks): ChunkIngest does nothing for a chunk already in it (command.ApplyChunkHandler.Handle, command.RecordChunkHandler.Handle); a refused chunk retried under the same X-Command-Id carries the same chunk id (bulkimport.RefusalChunkID).

// IdentityChunksSubscriber records Identity's team-import chunks on the import log:
// identity.members_imported.v1 (a committed chunk) and identity.member_import_refused.v1 (a chunk
// refused whole).
type IdentityChunksSubscriber struct {
	chunkRecorder
}

// NewIdentityChunksSubscriber wires the subscriber.
func NewIdentityChunksSubscriber(ingest ChunkIngest) *IdentityChunksSubscriber {
	return &IdentityChunksSubscriber{chunkRecorder{ingest: ingest}}
}

// HandleMembersImported is the typed cqrs handler for `identity.members_imported.v1`.
func (s *IdentityChunksSubscriber) HandleMembersImported(ctx context.Context, evt *identityevents.MembersImportedV1) error {
	return s.chunk(ctx, evt.ChunkFacts, evt.TenantIDClaim.String(), true)
}

// HandleMemberImportRefused is the typed cqrs handler for `identity.member_import_refused.v1`.
func (s *IdentityChunksSubscriber) HandleMemberImportRefused(ctx context.Context, evt *identityevents.MemberImportRefusedV1) error {
	return s.chunk(ctx, evt.ChunkFacts, evt.TenantIDClaim.String(), false)
}
