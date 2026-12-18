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
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	importsevents "github.com/leadkart/leadkart-go/internal/imports/integrationevents"
)

// HandlerHeldRowsReleased is the CI-stable handler name. DO NOT rename.
const HandlerHeldRowsReleased = "crm.subscribers.HeldRowsReleased"

// arch-test:idempotency-via-natural-key-precheck — a redelivery retries the same rows: a row that landed is
// a key its lead now carries, so the kind's command answers it already_there and writes nothing; the chunk
// id is derived from the release (bulkimport.ReleasedChunkID), so the import log counts the replayed chunk
// once.

// HeldRowsReleasedSubscriber lands the held rows an imports release names, for the kind CRM owns
// (customers): the cascade of design 2026-12-12 §4.2.3. The imports module publishes the release and each
// kind's owning module retries its own rows.
type HeldRowsReleasedSubscriber struct {
	retries map[bulkimport.Kind]rowsRetry
	log     *slog.Logger
}

// rowsRetry lands the held rows of one kind as a retry, under the chunk id the release derived.
type rowsRetry func(ctx context.Context, tid tenant.ID, actor bulkimport.Actor, retry *bulkimport.RetryOf, chunkID uuid.UUID) (bulkimport.LandingResult, error)

// NewHeldRowsReleasedSubscriber wires the subscriber. log is required.
func NewHeldRowsReleasedSubscriber(customers command.ImportCustomersHandler, log *slog.Logger) *HeldRowsReleasedSubscriber {
	if log == nil {
		panic("subscribers: NewHeldRowsReleasedSubscriber log required")
	}
	s := &HeldRowsReleasedSubscriber{retries: map[bulkimport.Kind]rowsRetry{}, log: log}
	s.retries[bulkimport.KindCustomers] = func(ctx context.Context, tid tenant.ID, actor bulkimport.Actor, retry *bulkimport.RetryOf, chunkID uuid.UUID) (bulkimport.LandingResult, error) {
		return customers.Handle(ctx, command.ImportCustomersCommand{TenantID: tid, Actor: actor, Retry: retry, ChunkID: chunkID, Released: true})
	}
	return s
}

// WithFollowUps adds the lead follow-ups kind to the cascade: its rows wait for the leads kind.
func (h *HeldRowsReleasedSubscriber) WithFollowUps(followUps command.ImportFollowUpsHandler) *HeldRowsReleasedSubscriber {
	h.retries[bulkimport.KindLeadFollowUps] = func(ctx context.Context, tid tenant.ID, actor bulkimport.Actor, retry *bulkimport.RetryOf, chunkID uuid.UUID) (bulkimport.LandingResult, error) {
		return followUps.Handle(ctx, command.ImportFollowUpsCommand{TenantID: tid, Actor: actor, Retry: retry, ChunkID: chunkID, Released: true})
	}
	return h
}

// WithLeads adds the leads kind to the cascade.
func (h *HeldRowsReleasedSubscriber) WithLeads(leads command.ImportLeadsHandler) *HeldRowsReleasedSubscriber {
	h.retries[bulkimport.KindLeads] = func(ctx context.Context, tid tenant.ID, actor bulkimport.Actor, retry *bulkimport.RetryOf, chunkID uuid.UUID) (bulkimport.LandingResult, error) {
		return leads.Handle(ctx, command.ImportLeadsCommand{TenantID: tid, Actor: actor, Retry: retry, ChunkID: chunkID, Released: true})
	}
	return h
}

// Handle is the typed cqrs handler for `imports.held_rows_released.v1`. Another module's kind is none of its
// business (nil). A row a person made stale since the release (edited, dismissed or landed meanwhile, or
// whose payload is no row) is skipped and logged once, and the other rows of the release land; a row that is
// not the release's to land, an unbound reader or a failure to land is returned and retried; a kind outside
// its cascade is dead-lettered at once.
func (h *HeldRowsReleasedSubscriber) Handle(ctx context.Context, evt *importsevents.HeldRowsReleasedV1) error {
	kind := bulkimport.Kind(evt.Kind)
	landed, ok := h.retries[kind]
	if !ok {
		return nil // another module's kind
	}
	envelope, ok := tenancy.FromContext(ctx)
	if !ok || envelope.String() != evt.TenantIDClaim.String() {
		return messaging.NonRetryable(fmt.Errorf("crm held rows released: envelope tenant %q does not match payload tenant %s", envelope, evt.TenantIDClaim))
	}
	retry := &bulkimport.RetryOf{Rows: make([]bulkimport.RowRef, len(evt.Rows)), CascadeKinds: bulkimport.ParseKinds(evt.CascadeKinds)}
	for i, r := range evt.Rows {
		retry.Rows[i] = bulkimport.RowRef{RowID: r.RowID, Version: r.Version}
	}
	out, err := landed(ctx, tenant.ID(evt.TenantIDClaim.String()), evt.Actor, retry, bulkimport.ReleasedChunkID(evt.ReleaseID, kind, evt.ImportID))
	for _, sk := range out.Skipped {
		h.log.WarnContext(ctx, "crm: a released row was left in the inbox", "release_id", evt.ReleaseID.String(), "kind", evt.Kind,
			"import_id", evt.ImportID.String(), "row_id", sk.Ref.RowID.String(), "version", sk.Ref.Version, "reason", sk.Reason.Error())
	}
	switch {
	case err == nil:
		return nil
	case errors.Is(err, bulkimport.ErrReleaseOutsideCascade):
		// A release of a kind outside its own cascade: redelivery cannot cure it (an imports bug made visible).
		return messaging.NonRetryable(fmt.Errorf("crm held rows released: %w", err))
	default:
		// Including a row that is not the release's to land (bulkimport.ErrReleasedRowAbsent) and an unbound
		// or failing reader: retried, then dead-lettered, never acknowledged.
		return fmt.Errorf("crm held rows released: %w", err)
	}
}
