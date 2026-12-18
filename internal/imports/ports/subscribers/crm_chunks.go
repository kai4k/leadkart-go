package subscribers

import (
	"context"

	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"
)

// HandlerCustomersImported is the CI-stable handler name. DO NOT rename.
const HandlerCustomersImported = "imports.subscribers.CustomersImported"

// arch-test:idempotency-via-dedup-ledger — apply and record share one tenant transaction and the chunk ledger (imports.import_chunks): ChunkIngest does nothing for a chunk already in it (command.ApplyChunkHandler.Handle, command.RecordChunkHandler.Handle); a refused chunk retried under the same X-Command-Id carries the same chunk id (bulkimport.RefusalChunkID).

// CRMChunksSubscriber takes in CRM's workbook chunks, for the inbox and the import log:
// crm.customers_imported.v1 (a landed customers chunk, or a retry from the Import inbox). A per-row
// chunk is never refused whole, so there is no refusal event.
type CRMChunksSubscriber struct {
	chunkRecorder
}

// NewCRMChunksSubscriber wires the subscriber.
func NewCRMChunksSubscriber(ingest ChunkIngest) *CRMChunksSubscriber {
	return &CRMChunksSubscriber{chunkRecorder{ingest: ingest}}
}

// HandleCustomersImported is the typed cqrs handler for `crm.customers_imported.v1`.
func (s *CRMChunksSubscriber) HandleCustomersImported(ctx context.Context, evt *crmevents.CustomersImportedV1) error {
	return s.chunk(ctx, evt.ChunkFacts, evt.TenantIDClaim.String(), true)
}

// HandlerLeadsImported is the CI-stable handler name. DO NOT rename.
const HandlerLeadsImported = "imports.subscribers.LeadsImported"

// HandleLeadsImported is the typed cqrs handler for `crm.leads_imported.v1` (a landed leads chunk, or a retry
// from the Import inbox).
func (s *CRMChunksSubscriber) HandleLeadsImported(ctx context.Context, evt *crmevents.LeadsImportedV1) error {
	return s.chunk(ctx, evt.ChunkFacts, evt.TenantIDClaim.String(), true)
}

// HandlerLeadFollowUpsImported is the CI-stable handler name. DO NOT rename.
const HandlerLeadFollowUpsImported = "imports.subscribers.LeadFollowUpsImported"

// HandleFollowUpsImported is the typed cqrs handler for `crm.lead_follow_ups_imported.v1` (a landed lead follow-ups chunk,
// or a retry from the Import inbox).
func (s *CRMChunksSubscriber) HandleFollowUpsImported(ctx context.Context, evt *crmevents.FollowUpsImportedV1) error {
	return s.chunk(ctx, evt.ChunkFacts, evt.TenantIDClaim.String(), true)
}
