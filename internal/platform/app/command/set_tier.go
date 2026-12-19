package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// TierWriter stores a tier's defaults; an unknown tier code is an error the writer wraps.
type TierWriter interface {
	SetTier(ctx context.Context, code platformlead.Tier, defaultSaleLimit int, basePricePaisa int64, by unverifiedcontact.MembershipID, at time.Time) error
}

// SetTierCommand is staff's change of a tier's defaults.
type SetTierCommand struct {
	Tier             platformlead.Tier
	DefaultSaleLimit int
	BasePricePaisa   int64
	Reason           string
	By               unverifiedcontact.MembershipID
}

// SetTierHandler sets a tier's default sale limit and base price. It applies to leads published after it (design call 6): a
// lead keeps the snapshot it was published with.
type SetTierHandler struct {
	tiers TierWriter
	now   func() time.Time
}

// NewSetTierHandler wires the handler.
func NewSetTierHandler(tiers TierWriter, now func() time.Time) SetTierHandler {
	if tiers == nil || now == nil {
		panic("command: NewSetTierHandler all dependencies required")
	}
	return SetTierHandler{tiers: tiers, now: now}
}

// Handle stores the tier.
func (h SetTierHandler) Handle(ctx context.Context, cmd SetTierCommand) error {
	if !cmd.Tier.IsValid() {
		return ErrTierNotFound
	}
	if err := checkStaffReason(cmd.Reason); err != nil {
		return err
	}
	switch {
	case cmd.DefaultSaleLimit < 1:
		return fieldcheck.Invalid(platformlead.ErrInvalid, "default_sale_limit", "invalid_sale_limit", "default_sale_limit must be at least 1")
	case cmd.BasePricePaisa < 0:
		return fieldcheck.Invalid(platformlead.ErrInvalid, "base_price_paisa", "invalid_price", "base_price_paisa must not be negative")
	}
	if err := h.tiers.SetTier(ctx, cmd.Tier, cmd.DefaultSaleLimit, cmd.BasePricePaisa, cmd.By, h.now()); err != nil {
		return fmt.Errorf("set tier: %w", err)
	}
	return nil
}

// ErrTierNotFound says the tier code names no tier; HTTP maps to 404.
var ErrTierNotFound = errors.New("set tier: tier not found")
