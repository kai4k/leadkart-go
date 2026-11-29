package commercepolicy

// Approvals are the limits a member may give or post without asking someone above them, per rank
// tier, per company (owner pick 1a: the tier the token's rank names). A request above the caller's
// limit goes to someone whose limit covers it (orders.approval_requests).
type Approvals struct {
	// DiscountLimitBps is the largest line discount a tier may give. The company cap
	// (pricing.discount_max_bps) bounds every tier: a tier above it reads as the cap.
	DiscountLimitBps TierLimits `json:"discount_limit_bps"`
	// WriteOffLimitPaise is the largest unpaid balance a tier may write off at once.
	WriteOffLimitPaise TierLimits `json:"write_off_limit_paise"`
}

// TierLimits is one limit per rank tier below the Administrator tier, which has its own rule.
type TierLimits struct {
	Default       int64 `json:"default"`
	TeamLead      int64 `json:"team_lead"`
	Manager       int64 `json:"manager"`
	SeniorManager int64 `json:"senior_manager"`
}

// CodeTierOrder refuses a tier limit below the limit of the tier under it.
const CodeTierOrder = "tier_order"

// The rank ladder the tiers follow (ADR 0069 H1; identity's role.HierarchyLevel*): lower is more
// senior. A rank at or above a threshold is in that tier.
const (
	rankAdminTier     = 10
	rankSeniorManager = 15
	rankManager       = 20
	rankTeamLead      = 30
)

// IsAdminTier reports whether rank is the Administrator tier or the owner: a decider there may decide
// any member's request, whoever they report to. A missing rank is not.
func IsAdminTier(rank *int) bool { return rank != nil && *rank <= rankAdminTier }

func defaultApprovals() Approvals {
	return Approvals{
		DiscountLimitBps:   TierLimits{Default: 500, TeamLead: 800, Manager: 1200, SeniorManager: 1500},
		WriteOffLimitPaise: TierLimits{Default: 0, TeamLead: 0, Manager: 50000, SeniorManager: 200000},
	}
}

// tier returns the limit of the tier rank falls in, or false for the Administrator tier and the
// owner. A missing rank claim is the default tier: it never widens a limit.
func (t TierLimits) tier(rank *int) (int64, bool) {
	switch {
	case rank == nil:
		return t.Default, true
	case *rank <= rankAdminTier:
		return 0, false
	case *rank <= rankSeniorManager:
		return t.SeniorManager, true
	case *rank <= rankManager:
		return t.Manager, true
	case *rank <= rankTeamLead:
		return t.TeamLead, true
	default:
		return t.Default, true
	}
}

// DiscountLimitBps is the largest line discount a member of rank may give without approval: their
// tier's limit, bounded by the company cap; the cap itself for the Administrator tier and the owner.
func (p Policy) DiscountLimitBps(rank *int) int {
	limit, ok := p.Approvals.DiscountLimitBps.tier(rank)
	if !ok || limit > int64(p.Pricing.DiscountMaxBps) {
		return p.Pricing.DiscountMaxBps
	}
	return int(limit)
}

// WriteOff is a write-off limit: Paise, or no limit at all (the outstanding balance bounds it).
type WriteOff struct {
	Paise     int64
	Unlimited bool
}

// Covers reports whether the limit covers amount.
func (w WriteOff) Covers(amount int64) bool { return w.Unlimited || amount <= w.Paise }

// WriteOffLimit is the largest balance a member of rank may write off without approval. The
// Administrator tier and the owner have no limit.
func (p Policy) WriteOffLimit(rank *int) WriteOff {
	limit, ok := p.Approvals.WriteOffLimitPaise.tier(rank)
	if !ok {
		return WriteOff{Unlimited: true}
	}
	return WriteOff{Paise: limit}
}

// validateTierOrder refuses a tier below the tier under it, keyed on the higher tier.
func validateTierOrder(errs FieldErrors, prefix string, t TierLimits) {
	if t.TeamLead < t.Default {
		errs.add(prefix+".team_lead", CodeTierOrder)
	}
	if t.Manager < t.TeamLead {
		errs.add(prefix+".manager", CodeTierOrder)
	}
	if t.SeniorManager < t.Manager {
		errs.add(prefix+".senior_manager", CodeTierOrder)
	}
}
