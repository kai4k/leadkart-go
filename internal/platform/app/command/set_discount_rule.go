package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// DiscountRuleWriter stores the volume discount rule.
type DiscountRuleWriter interface {
	SetDiscountRule(ctx context.Context, rule platformlead.VolumeDiscount, by unverifiedcontact.MembershipID, at time.Time) error
}

// SetDiscountRuleCommand is staff's change of the volume discount rule.
type SetDiscountRuleCommand struct {
	PerShareBps int
	CapBps      int
	Reason      string
	By          unverifiedcontact.MembershipID
}

// SetDiscountRuleHandler sets the volume discount rule. A lead's price follows it from its next purchase or listing change.
type SetDiscountRuleHandler struct {
	rules DiscountRuleWriter
	now   func() time.Time
}

// NewSetDiscountRuleHandler wires the handler.
func NewSetDiscountRuleHandler(rules DiscountRuleWriter, now func() time.Time) SetDiscountRuleHandler {
	if rules == nil || now == nil {
		panic("command: NewSetDiscountRuleHandler all dependencies required")
	}
	return SetDiscountRuleHandler{rules: rules, now: now}
}

// Handle stores the rule.
func (h SetDiscountRuleHandler) Handle(ctx context.Context, cmd SetDiscountRuleCommand) error {
	if err := checkStaffReason(cmd.Reason); err != nil {
		return err
	}
	rule, err := platformlead.NewVolumeDiscount(cmd.PerShareBps, cmd.CapBps)
	if err != nil {
		return err //nolint:wrapcheck // the field refusal, as the port answers it
	}
	if err := h.rules.SetDiscountRule(ctx, rule, cmd.By, h.now()); err != nil {
		return fmt.Errorf("set discount rule: %w", err)
	}
	return nil
}
