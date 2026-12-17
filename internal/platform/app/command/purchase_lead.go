package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

// PurchaseLeadCommand is the tenant "buy this lead" input. The price is
// computed server-side at purchase time (ADR 0065 dynamic pricing) — the
// client does not propose an amount.
type PurchaseLeadCommand struct {
	PlatformLeadID         platformlead.ID
	PurchasingTenantID     platformlead.TenantID
	PurchasingMembershipID unverifiedcontact.MembershipID
}

// PurchaseLeadResult holds the purchase ID — the UUID that also rides
// LeadPurchasedV1.PurchaseID for downstream correlation (CRM's
// LeadPurchasedV1 → CrmLead projection) — plus the amount the buyer was
// charged (0 under a free allowance).
type PurchaseLeadResult struct {
	PurchaseID  string // UUIDv7
	AmountPaisa int64  // what the buyer paid
}

// ErrLeadNotFound signals an unknown cmd.PlatformLeadID.
var ErrLeadNotFound = errors.New("purchase lead: lead not found")

// ErrLeadSoldOut signals the lead has reached its sale limit; HTTP maps to 409.
var ErrLeadSoldOut = errors.New("purchase lead: lead sold out")

// ErrLeadAlreadyPurchased signals the buying tenant already owns this lead;
// HTTP maps to 409.
var ErrLeadAlreadyPurchased = errors.New("purchase lead: already purchased by tenant")

// PurchaseLeadHandler runs the marketplace purchase in one TxScopePlatform tx: take the
// buyer's allowance from its LeadAccount (a refusal, [leadaccount.CodeOf], leaves the lead
// available), record the purchase on the PlatformLead under a row lock (the sale limit is
// race-free), then enqueue LeadPurchasedV1. This one-transaction form is the interim the
// purchase saga (request → charge → confirm, design call 1) replaces.
type PurchaseLeadHandler struct {
	uow           pg.UnitOfWork
	leads         platformlead.Repository
	accounts      leadaccount.Repository
	tiers         TierReader
	outboxEnq     OutboxEnqueuer
	now           func() time.Time
	newPurchaseID func() string
}

// NewPurchaseLeadHandler wires the handler.
//
// newPurchaseID is injected per TestArch_HandlersInjectIDFactory; tests
// inject a deterministic counter for pinnable IDs.
func NewPurchaseLeadHandler(
	uow pg.UnitOfWork,
	leads platformlead.Repository,
	accounts leadaccount.Repository,
	tiers TierReader,
	outboxEnq OutboxEnqueuer,
	now func() time.Time,
	newPurchaseID func() string,
) PurchaseLeadHandler {
	if tiers == nil {
		panic("command: NewPurchaseLeadHandler tiers reader required")
	}
	if newPurchaseID == nil {
		panic("command: NewPurchaseLeadHandler newPurchaseID required")
	}
	if now == nil {
		panic("command: NewPurchaseLeadHandler now required")
	}
	return PurchaseLeadHandler{
		uow: uow, leads: leads, accounts: accounts, tiers: tiers, outboxEnq: outboxEnq,
		now: now, newPurchaseID: newPurchaseID,
	}
}

// purchasePackageDiscountBps is the buyer's subscription-package discount in
// basis points. Zero until the tenant subscription/package concept lands
// (ADR 0065 — the pricing hook is wired, the input defaults to 0).
const purchasePackageDiscountBps = 0

// Handle runs the purchase. A refusal of the account answers with its leadaccount sentinel
// (ErrAllowanceExhausted, ErrDailyCapReached, ErrEntitlementEnded, ErrPaidModeUnavailable).
func (h PurchaseLeadHandler) Handle(ctx context.Context, cmd PurchaseLeadCommand) (PurchaseLeadResult, error) {
	purchaseID := h.newPurchaseID()
	now := h.now()
	var chargedPaisa int64
	err := h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		// Resolve the lead's tier config (base price + default sale limit) for
		// pricing + the limit invariant.
		lead0, err := h.leads.GetByID(ctx, cmd.PlatformLeadID)
		if err != nil {
			if errors.Is(err, platformlead.ErrNotFound) {
				return ErrLeadNotFound
			}
			return fmt.Errorf("load lead: %w", err)
		}
		tierCfg, err := h.tiers.GetTier(ctx, lead0.Tier())
		if err != nil {
			return fmt.Errorf("resolve tier %q: %w", lead0.Tier(), err)
		}
		listPrice := platformlead.ComputePurchasePricePaisa(tierCfg.BasePricePaisa, lead0.PurchaseCount(), purchasePackageDiscountBps)

		// Charge first: never record the purchase before the account took it, so a refusal leaves the
		// lead available.
		err = h.accounts.UpdateByID(ctx, leadaccount.TenantID(cmd.PurchasingTenantID.String()), func(a *leadaccount.LeadAccount) (bool, error) {
			c, err := a.Charge(purchaseID, listPrice, now)
			if err != nil {
				return false, err
			}
			chargedPaisa = c.AmountPaisa
			return true, nil
		})
		switch {
		case errors.Is(err, leadaccount.ErrNotFound):
			return leadaccount.ErrPaidModeUnavailable // no account = a paid one, and paid is off
		case err != nil:
			return err
		}

		// Record the purchase under a row lock (the repo's UpdateByID locks the lead + hydrates the buyer set)
		// so the count-based limit is race-free. The mapper suppresses PurchasedEvent: LeadPurchasedV1 is
		// emitted directly below.
		err = h.leads.UpdateByID(ctx, cmd.PlatformLeadID, func(l *platformlead.PlatformLead) (bool, error) {
			return true, l.RecordPurchase(
				purchaseID,
				cmd.PurchasingTenantID,
				cmd.PurchasingMembershipID,
				chargedPaisa,
				tierCfg.DefaultSaleLimit,
				now,
			)
		})
		if err != nil {
			switch {
			case errors.Is(err, platformlead.ErrNotFound):
				return ErrLeadNotFound
			case errors.Is(err, platformlead.ErrSoldOut):
				return ErrLeadSoldOut
			case errors.Is(err, platformlead.ErrAlreadyPurchased):
				return ErrLeadAlreadyPurchased
			default:
				return fmt.Errorf("record purchase: %w", err)
			}
		}

		// Re-load to grab the LeadSnapshot for the wire event.
		lead, err := h.leads.GetByID(ctx, cmd.PlatformLeadID)
		if err != nil {
			return fmt.Errorf("reload lead: %w", err)
		}

		tid, err := uuid.Parse(cmd.PurchasingTenantID.String())
		if err != nil {
			return fmt.Errorf("lead-purchased: tenant id: %w", err)
		}
		// Emit LeadPurchasedV1 (TenantScoped to the purchaser) with a full
		// snapshot for CRM autonomy. Per-purchase event (ADR 0065). UUIDs ride
		// as strings (ADR 0059).
		purchasedEv := integrationevents.LeadPurchasedV1{
			PurchaseID:              purchaseID,
			TenantIDClaim:           tid,
			PlatformLeadID:          cmd.PlatformLeadID.String(),
			PurchasedAt:             now.UTC(),
			PurchasedByMembershipID: cmd.PurchasingMembershipID.String(),
			AmountPaisa:             chargedPaisa,
			LeadSnapshot:            integrationevents.SnapshotFromForm(lead.Form()),
		}
		if err := h.outboxEnq.EnqueueInTx(ctx, purchasedEv); err != nil {
			return fmt.Errorf("enqueue lead-purchased: %w", err)
		}
		return nil
	})
	if err != nil {
		return PurchaseLeadResult{}, err
	}
	return PurchaseLeadResult{PurchaseID: purchaseID, AmountPaisa: chargedPaisa}, nil
}
