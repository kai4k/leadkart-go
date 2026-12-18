package command

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/distribution"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// MaxRulesReason is the longest reason staff give for a change of the rules.
const MaxRulesReason = 500

// SetDistributionRulesCommand is a company's new rule set, written by one of its members.
type SetDistributionRulesCommand struct {
	TenantID tenant.ID
	By       string
	Input    distribution.Input
	Reason   string
}

// SetDistributionRulesHandler writes a company's distribution rules, checking that every member they name is still with the company.
type SetDistributionRulesHandler struct {
	rules   distribution.Repository
	members CurrentMemberChecker
	now     func() time.Time
}

// NewSetDistributionRulesHandler wires the handler.
func NewSetDistributionRulesHandler(rules distribution.Repository, members CurrentMemberChecker, now func() time.Time) SetDistributionRulesHandler {
	if rules == nil || members == nil || now == nil {
		panic("command: NewSetDistributionRulesHandler all dependencies required")
	}
	return SetDistributionRulesHandler{rules: rules, members: members, now: now}
}

// Handle stores the rules: replacing the company's set (every rotation starts again) or writing its first. A member who is not with the
// company is a field refusal naming the rule (rules[i].members, not_a_member), or the fallback.
func (h SetDistributionRulesHandler) Handle(ctx context.Context, cmd SetDistributionRulesCommand) error {
	if strings.TrimSpace(cmd.Reason) == "" {
		return fieldcheck.Invalid(distribution.ErrInvalid, "reason", "required", "a reason is required")
	}
	if len(cmd.Reason) > MaxRulesReason {
		return fieldcheck.Invalid(distribution.ErrInvalid, "reason", "too_long", "a reason is at most %d characters", MaxRulesReason)
	}
	now := h.now()
	// the shape first: a rule set that cannot hold is refused before any member is looked up
	if _, err := distribution.NewRules(cmd.TenantID, cmd.Input, cmd.By, now); err != nil {
		return fmt.Errorf("set distribution rules: %w", err)
	}
	if err := h.checkMembers(ctx, cmd); err != nil {
		return err
	}
	err := h.rules.UpdateByID(ctx, cmd.TenantID, func(r *distribution.Rules) (bool, error) {
		return true, r.Replace(cmd.Input, cmd.By, now)
	})
	if errors.Is(err, distribution.ErrNotFound) {
		first, ferr := distribution.NewRules(cmd.TenantID, cmd.Input, cmd.By, now)
		if ferr != nil {
			return fmt.Errorf("set distribution rules: %w", ferr)
		}
		err = h.rules.Add(ctx, first)
		if errors.Is(err, distribution.ErrExists) { // a rival wrote the first set meanwhile: this one replaces it
			err = h.rules.UpdateByID(ctx, cmd.TenantID, func(r *distribution.Rules) (bool, error) {
				return true, r.Replace(cmd.Input, cmd.By, now)
			})
		}
	}
	if err != nil {
		return fmt.Errorf("set distribution rules: %w", err)
	}
	return nil
}

func (h SetDistributionRulesHandler) checkMembers(ctx context.Context, cmd SetDistributionRulesCommand) error {
	current := map[string]bool{}
	is := func(m string) (bool, error) {
		if v, ok := current[m]; ok {
			return v, nil
		}
		ok, err := h.members.IsCurrentMember(ctx, tenancy.ID(cmd.TenantID), m)
		if err != nil {
			return false, fmt.Errorf("set distribution rules: look up member: %w", err)
		}
		current[m] = ok
		return ok, nil
	}
	for i, rule := range cmd.Input.Rules {
		for _, m := range rule.Members {
			if ok, err := is(m); err != nil {
				return err
			} else if !ok {
				return fieldcheck.Invalid(distribution.ErrInvalid, fmt.Sprintf("rules[%d].members", i), "not_a_member", "a member of the rule is not with the company")
			}
		}
	}
	if f := cmd.Input.FallbackMembershipID; f != "" {
		if ok, err := is(f); err != nil {
			return err
		} else if !ok {
			return fieldcheck.Invalid(distribution.ErrInvalid, "fallback_membership_id", "not_a_member", "the fallback is not with the company")
		}
	}
	return nil
}
