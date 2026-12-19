package distribution

import (
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/gststate"
)

// Kind is how a rule picks among its members: both rotate through them in turn.
type Kind string

const (
	// KindTerritory is a rule for the leads of an area: it names at least one of pincode prefixes, districts and states.
	KindTerritory Kind = "territory"
	// KindRoundRobin is a rule that may name no area: it takes every lead no rule above it took.
	KindRoundRobin Kind = "round_robin"
)

// The bounds of a rule set.
const (
	MaxRules          = 20
	MaxMembersPerRule = 50
	MaxCriteria       = 100
	MaxFirstCallHours = 720
	// FallbackIndex is the rule index of a pick the fallback member made.
	FallbackIndex = -1
)

// Match is the area of a rule. A lead matches when it matches every group the rule names (an empty group names nothing), and a group
// matches on any one of its entries.
type Match struct {
	PincodePrefixes []string
	Districts       []string
	// States are GST state codes ("27"), as a lead's profile holds them.
	States []string
}

func (m Match) empty() bool {
	return len(m.PincodePrefixes) == 0 && len(m.Districts) == 0 && len(m.States) == 0
}

// matches is whether the lead is inside the area.
func (m Match) matches(f LeadFacts) bool {
	if len(m.PincodePrefixes) > 0 && !anyPrefix(m.PincodePrefixes, f.Pincode) {
		return false
	}
	if len(m.Districts) > 0 && !anyFold(m.Districts, f.District) {
		return false
	}
	if len(m.States) > 0 && !anyFold(m.States, f.StateCode) {
		return false
	}
	return true
}

func anyPrefix(prefixes []string, pincode string) bool {
	for _, p := range prefixes {
		if pincode != "" && strings.HasPrefix(pincode, p) {
			return true
		}
	}
	return false
}

func anyFold(set []string, v string) bool {
	if v == "" {
		return false
	}
	for _, s := range set {
		if strings.EqualFold(s, strings.TrimSpace(v)) {
			return true
		}
	}
	return false
}

// Rule is one rule of the set. Next is where its rotation stands: the index of the member the next lead goes to; never on the wire.
type Rule struct {
	Kind    Kind
	Match   Match
	Members []string
	Next    int
}

// RuleInput is a rule as staff write it.
type RuleInput struct {
	Kind    Kind
	Match   Match
	Members []string
}

// LeadFacts are what a lead is matched on.
type LeadFacts struct {
	Pincode   string
	District  string
	StateCode string
}

// Pick is who a lead goes to and by which rule (FallbackIndex for the fallback member).
type Pick struct {
	Member    string
	RuleIndex int
}

// validateRule refuses a rule that cannot route, naming its field (rules[i].field).
func validateRule(i int, in RuleInput) error {
	at := func(field string) string {
		if field == "" {
			return fmt.Sprintf("rules[%d]", i)
		}
		return fmt.Sprintf("rules[%d].%s", i, field)
	}
	switch in.Kind {
	case KindTerritory, KindRoundRobin:
	default:
		return fieldcheck.Invalid(ErrInvalid, at("kind"), "invalid_kind", "kind must be territory or round_robin")
	}
	if len(in.Members) == 0 {
		return fieldcheck.Invalid(ErrInvalid, at("members"), "required", "a rule needs a member")
	}
	if len(in.Members) > MaxMembersPerRule {
		return fieldcheck.Invalid(ErrInvalid, at("members"), "too_many", "a rule takes at most %d members", MaxMembersPerRule)
	}
	seen := make(map[string]struct{}, len(in.Members))
	for _, m := range in.Members {
		if _, err := uuid.Parse(m); err != nil {
			return fieldcheck.Invalid(ErrInvalid, at("members"), "invalid_id", "a member is a membership id")
		}
		if _, dup := seen[m]; dup {
			return fieldcheck.Invalid(ErrInvalid, at("members"), "duplicate", "a member is in the rule twice")
		}
		seen[m] = struct{}{}
	}
	if in.Kind == KindTerritory && in.Match.empty() {
		return fieldcheck.Invalid(ErrInvalid, at(""), "territory_needs_an_area", "a territory rule names a pincode prefix, a district or a state")
	}
	return validateMatch(i, in.Match)
}

func validateMatch(i int, m Match) error {
	at := func(field string) string {
		if field == "" {
			return fmt.Sprintf("rules[%d]", i)
		}
		return fmt.Sprintf("rules[%d].%s", i, field)
	}
	if len(m.PincodePrefixes) > MaxCriteria || len(m.Districts) > MaxCriteria || len(m.States) > MaxCriteria {
		return fieldcheck.Invalid(ErrInvalid, at(""), "too_many", "a rule names at most %d of each", MaxCriteria)
	}
	for _, p := range m.PincodePrefixes {
		if !isPincodePrefix(p) {
			return fieldcheck.Invalid(ErrInvalid, at("pincode_prefixes"), "invalid_pincode_prefix", "a pincode prefix is one to six digits")
		}
	}
	for _, d := range m.Districts {
		if strings.TrimSpace(d) == "" || len(d) > 100 {
			return fieldcheck.Invalid(ErrInvalid, at("districts"), "invalid_district", "a district is a name of at most 100 characters")
		}
	}
	for _, s := range m.States {
		if !gststate.IsCurrentCode(s) {
			return fieldcheck.Invalid(ErrInvalid, at("states"), "invalid_state", "a state is the GST code of a current state")
		}
	}
	return nil
}

func isPincodePrefix(p string) bool {
	if len(p) < 1 || len(p) > 6 {
		return false
	}
	for _, c := range p {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
