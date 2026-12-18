// Package command holds CRM command handlers per TDL canon — one file
// per use case, one struct per handler with NewX + Handle.
//
// Per ADR 0047 boundary discipline: this package may NOT import
// internal/crm/adapters/db, pgx, pgxpool, pgtype, or internal/crm/adapters
// (concrete). Handlers depend on domain repository interfaces and the
// platform `pg.UnitOfWork` interface only.
package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrPurchaseAlreadyIngested surfaces when the subscriber receives a
// retry / replay for a purchase that has already been turned into a
// CrmLead. Per ADR 0060 the natural-key (source_purchase_id UNIQUE)
// makes the path safely retriable — this typed error lets the
// subscriber log "duplicate, dropped" + return nil so Watermill marks
// the message as ACK'd.
var ErrPurchaseAlreadyIngested = errors.New("crm ingest: purchase already ingested")

// IngestPurchasedLeadCommand carries the data the subscriber decodes
// from `platform.lead-purchased.v1`. TenantID is the OWNING tenant —
// distinct from the Platform tenant; the subscriber sets it from the
// envelope's TenantID claim.
//
// PurchaseID is the natural idempotency key per ADR 0060 — the handler
// SHORT-CIRCUITS when GetBySourcePurchaseID(ctx, PurchaseID) returns a
// non-nil lead, leaving the existing row untouched.
type IngestPurchasedLeadCommand struct {
	PurchaseID              string
	TenantID                tenant.ID
	PlatformLeadID          string
	PurchasedByMembershipID string
	// AssignToMembershipID is the member the buyer handed the lead to at checkout (empty: none). It takes effect only for a lead the
	// purchase creates, and only while the member is still with the company; a lead the number attaches to keeps its owner.
	AssignToMembershipID string
	Snapshot             crmlead.PurchaseSnapshot
}

// IngestPurchasedLeadResult is the handler's success payload. LeadID is
// the freshly-created lead's ID (or the existing one's ID on duplicate
// — caller can distinguish via the AlreadyExisted flag).
type IngestPurchasedLeadResult struct {
	LeadID         crmlead.ID
	AlreadyExisted bool
	// Attached is true when the purchase joined the lead that already held the number, instead of creating one.
	Attached bool
}

// IngestPurchasedLeadHandler ingests a purchased lead into the
// consuming tenant's CRM. Idempotent: a same-PurchaseID retry returns
// the existing lead's ID with AlreadyExisted=true + no events emitted.
type IngestPurchasedLeadHandler struct {
	leads     crmlead.Repository
	phones    crmlead.PhoneFinder
	history   assignmenthistory.Repository
	uow       pg.TenantUnitOfWork
	members   CurrentMemberChecker
	now       func() time.Time
	newLeadID func() crmlead.ID
	newHistID func() assignmenthistory.ID
}

// NewIngestPurchasedLeadHandler wires the handler against the lead
// repository interface. `now` is the injected wall-clock (Pure Domain
// canon — ADR 0047); nil → time.Now.
//
// newLeadID is the CrmLead ID factory per the
// `TestArch_HandlersInjectIDFactory` discipline. Production passes
// `func() crmlead.ID { return crmlead.ID(ids.NewV7().String()) }`;
// tests inject a deterministic counter so the minted ID is pinnable.
func NewIngestPurchasedLeadHandler(
	leads crmlead.Repository, phones crmlead.PhoneFinder, history assignmenthistory.Repository, uow pg.TenantUnitOfWork,
	members CurrentMemberChecker, now func() time.Time, newLeadID func() crmlead.ID, newHistID func() assignmenthistory.ID,
) IngestPurchasedLeadHandler {
	if leads == nil {
		panic("command: NewIngestPurchasedLeadHandler leads repository required")
	}
	if phones == nil {
		panic("command: NewIngestPurchasedLeadHandler phone finder required")
	}
	if newLeadID == nil {
		panic("command: NewIngestPurchasedLeadHandler newLeadID required")
	}
	if history == nil || uow == nil || members == nil || newHistID == nil {
		panic("command: NewIngestPurchasedLeadHandler history, uow, members and newHistID required")
	}
	if now == nil {
		panic("command: NewIngestPurchasedLeadHandler now required")
	}
	return IngestPurchasedLeadHandler{leads: leads, phones: phones, history: history, uow: uow, members: members, now: now, newLeadID: newLeadID, newHistID: newHistID}
}

// Handle is the subscriber entrypoint. Returns nil + AlreadyExisted=true
// on duplicate; otherwise creates a fresh CrmLead + persists.
func (h IngestPurchasedLeadHandler) Handle(ctx context.Context, cmd IngestPurchasedLeadCommand) (IngestPurchasedLeadResult, error) {
	if cmd.PurchaseID == "" {
		return IngestPurchasedLeadResult{}, errors.New("crm ingest: purchase id required")
	}
	if cmd.TenantID == "" {
		return IngestPurchasedLeadResult{}, errors.New("crm ingest: tenant id required")
	}

	// Idempotency check first — survives broker replay AND cold rebuild.
	existing, err := h.leads.GetBySourcePurchaseID(ctx, cmd.TenantID, cmd.PurchaseID)
	switch {
	case err == nil && existing != nil:
		return IngestPurchasedLeadResult{LeadID: existing.ID(), AlreadyExisted: true}, nil
	case errors.Is(err, crmlead.ErrNotFound):
		// expected path — fall through to create
	case err != nil:
		return IngestPurchasedLeadResult{}, fmt.Errorf("crm ingest: lookup by purchase id: %w", err)
	}

	// Hydrate the snapshot with provenance fields the wire envelope
	// supplied at the top level (PurchaseID + PlatformLeadID +
	// PurchasedByMembershipID) — the subscriber may pass them either
	// on the snapshot OR on the command top-level; we normalise here.
	snap := cmd.Snapshot
	if snap.PurchaseID == "" {
		snap.PurchaseID = cmd.PurchaseID
	}
	if snap.PlatformLeadID == "" {
		snap.PlatformLeadID = cmd.PlatformLeadID
	}
	if snap.PurchasedByMembershipID == "" {
		snap.PurchasedByMembershipID = cmd.PurchasedByMembershipID
	}

	// A number the company already holds is that lead's: attach the purchase to the oldest holder (design 2.9).
	if snap.MobileE164 != "" {
		holder, err := h.phones.FindByPhone(ctx, cmd.TenantID, snap.MobileE164, "")
		switch {
		case err == nil:
			if err := h.leads.UpdateByID(ctx, cmd.TenantID, holder.LeadID, func(l *crmlead.CrmLead) (bool, error) {
				return true, l.AttachPurchase(snap.PurchaseID, snap.PlatformLeadID, h.now())
			}); err != nil {
				return IngestPurchasedLeadResult{}, fmt.Errorf("crm ingest: attach: %w", err)
			}
			return IngestPurchasedLeadResult{LeadID: holder.LeadID, Attached: true}, nil
		case errors.Is(err, crmlead.ErrNotFound):
			// nobody holds it: create as before
		default:
			return IngestPurchasedLeadResult{}, fmt.Errorf("crm ingest: find holder: %w", err)
		}
	}

	return h.create(ctx, cmd, snap)
}

// create makes the lead the purchase brings, assigned to the buyer's pick when they are still with the company, and persists it
// (with the assignment's history row in one transaction).
func (h IngestPurchasedLeadHandler) create(ctx context.Context, cmd IngestPurchasedLeadCommand, snap crmlead.PurchaseSnapshot) (IngestPurchasedLeadResult, error) {
	leadID := h.newLeadID()
	// The buyer's pick receives the lead only while still with the company; a leaver leaves it in the pool (the platform
	// already judged the pick at checkout, the company may have changed since).
	assignee, err := h.assignee(ctx, cmd.TenantID, cmd.AssignToMembershipID)
	if err != nil {
		return IngestPurchasedLeadResult{}, err
	}
	snap.AssignTo = assignee
	lead, err := crmlead.NewFromPurchaseSnapshot(leadID, cmd.TenantID, snap, h.now())
	if err != nil {
		return IngestPurchasedLeadResult{}, fmt.Errorf("crm ingest: factory: %w", err)
	}
	if assignee == "" {
		if err := h.leads.Add(ctx, lead); err != nil {
			return IngestPurchasedLeadResult{}, fmt.Errorf("crm ingest: persist: %w", err)
		}
		return IngestPurchasedLeadResult{LeadID: leadID, AlreadyExisted: false}, nil
	}
	entry, err := assignmenthistory.New(h.newHistID(), cmd.TenantID, leadID, "", assignee, snap.PurchasedByMembershipID, "", h.now(), h.now())
	if err != nil {
		return IngestPurchasedLeadResult{}, fmt.Errorf("crm ingest: history factory: %w", err)
	}
	err = h.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
		if err := h.leads.Add(ctx, lead); err != nil {
			return fmt.Errorf("crm ingest: persist: %w", err)
		}
		if err := h.history.Add(ctx, entry); err != nil {
			return fmt.Errorf("crm ingest: history persist: %w", err)
		}
		return nil
	})
	if err != nil {
		return IngestPurchasedLeadResult{}, err
	}
	return IngestPurchasedLeadResult{LeadID: leadID, AlreadyExisted: false}, nil
}

// assignee is who the new lead is handed to: the buyer's pick when they are still a member of the company, else nobody.
func (h IngestPurchasedLeadHandler) assignee(ctx context.Context, tid tenant.ID, pick string) (string, error) {
	if pick == "" {
		return "", nil
	}
	current, err := h.members.IsCurrentMember(ctx, tenancy.ID(tid), pick)
	if err != nil {
		return "", fmt.Errorf("crm ingest: look up assignee: %w", err)
	}
	if !current {
		return "", nil
	}
	return pick, nil
}
