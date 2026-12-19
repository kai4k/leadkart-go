package command

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// MaxStaffReason bounds the reason staff give for a catalogue change.
const MaxStaffReason = 500

// checkStaffReason refuses a missing or over-long reason, naming the field.
func checkStaffReason(reason string) error {
	switch r := strings.TrimSpace(reason); {
	case r == "":
		return fieldcheck.Invalid(platformlead.ErrInvalid, "reason", "required", "a reason is required")
	case len(r) > MaxStaffReason:
		return fieldcheck.Invalid(platformlead.ErrInvalid, "reason", "too_long", "reason must be at most %d characters", MaxStaffReason)
	}
	return nil
}

// EditListingCommand is staff's change of what a lead is listed with. A nil field is left as it is; SetPriceOverride says the
// override is part of the change (PriceOverridePaisa nil then clears it). A new Tier takes the tier's base price and, without a
// SaleLimit, its default limit; a SaleLimit alone keeps the lead's tier and base price.
type EditListingCommand struct {
	LeadID             platformlead.ID
	Tier               *platformlead.Tier
	SaleLimit          *int
	SetPriceOverride   bool
	PriceOverridePaisa *int64
	GstVerified        *bool
	PublicNote         *string
	Reason             string
}

// EditListingHandler changes a lead's listing facts: ONE aggregate, the lead.
type EditListingHandler struct {
	leads platformlead.Repository
	tiers TierReader
	now   func() time.Time
}

// NewEditListingHandler wires the handler.
func NewEditListingHandler(leads platformlead.Repository, tiers TierReader, now func() time.Time) EditListingHandler {
	if leads == nil || tiers == nil || now == nil {
		panic("command: NewEditListingHandler all dependencies required")
	}
	return EditListingHandler{leads: leads, tiers: tiers, now: now}
}

// Handle applies the change. A sale limit below the slots held is [platformlead.ErrLimitBelowBuyers]; an unknown lead is
// [platformlead.ErrNotFound].
func (h EditListingHandler) Handle(ctx context.Context, cmd EditListingCommand) error {
	cfg, err := h.check(ctx, cmd)
	if err != nil {
		return err
	}
	now := h.now()
	err = h.leads.UpdateByID(ctx, cmd.LeadID, func(l *platformlead.PlatformLead) (bool, error) {
		if err := applyTierAndLimit(l, cmd, cfg, now); err != nil {
			return false, err
		}
		if cmd.SetPriceOverride {
			if err := l.OverridePrice(cmd.PriceOverridePaisa, now); err != nil {
				return false, err
			}
		}
		if cmd.GstVerified != nil {
			l.RecordGstCheck(*cmd.GstVerified, now)
		}
		if cmd.PublicNote != nil {
			if err := l.WriteNoteForBuyers(*cmd.PublicNote, now); err != nil {
				return false, err
			}
		}
		return true, nil
	})
	if err != nil {
		if errors.Is(err, platformlead.ErrNotFound) {
			return err
		}
		return fmt.Errorf("edit listing: %w", err)
	}
	return nil
}

// check refuses what no lead can take, naming the field, and resolves the tier a change of tier moves to.
func (h EditListingHandler) check(ctx context.Context, cmd EditListingCommand) (platformlead.TierConfig, error) {
	var cfg platformlead.TierConfig
	if err := checkStaffReason(cmd.Reason); err != nil {
		return cfg, err
	}
	if cmd.Tier != nil {
		if !cmd.Tier.IsValid() {
			return cfg, fieldcheck.Invalid(platformlead.ErrInvalid, "tier", "invalid_tier", "tier is not offered")
		}
		var err error
		if cfg, err = h.tiers.GetTier(ctx, *cmd.Tier); err != nil {
			return cfg, fmt.Errorf("resolve tier: %w", err)
		}
	}
	switch {
	case cmd.SaleLimit != nil && *cmd.SaleLimit < 1:
		return cfg, fieldcheck.Invalid(platformlead.ErrInvalid, "sale_limit", "invalid_sale_limit", "sale_limit must be at least 1")
	case cmd.PriceOverridePaisa != nil && *cmd.PriceOverridePaisa < 0:
		return cfg, fieldcheck.Invalid(platformlead.ErrInvalid, "price_override_paisa", "invalid_price", "price must not be negative")
	case cmd.PublicNote != nil && len(strings.TrimSpace(*cmd.PublicNote)) > MaxPublicNote:
		return cfg, fieldcheck.Invalid(platformlead.ErrInvalid, "public_note", "too_long", "public_note must be at most %d characters", MaxPublicNote)
	}
	return cfg, nil
}

// applyTierAndLimit moves the lead to the tier (with the tier's defaults unless a limit came with it) or changes its limit alone.
func applyTierAndLimit(l *platformlead.PlatformLead, cmd EditListingCommand, cfg platformlead.TierConfig, now time.Time) error {
	switch {
	case cmd.Tier != nil:
		limit := cfg.DefaultSaleLimit
		if cmd.SaleLimit != nil {
			limit = *cmd.SaleLimit
		}
		return l.ChangeTier(*cmd.Tier, limit, cfg.BasePricePaisa, now) //nolint:wrapcheck // the aggregate's own refusal
	case cmd.SaleLimit != nil:
		return l.ChangeTier(l.Tier(), *cmd.SaleLimit, l.Listing().BasePricePaisa, now) //nolint:wrapcheck // the aggregate's own refusal
	}
	return nil
}
