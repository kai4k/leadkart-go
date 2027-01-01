// Package distribution is a company's rules for who a new lead goes to: territory and round-robin rules in order, a cap of open leads
// per member, a fallback member and the hours within which a newly assigned lead is to be called (design call 23). One aggregate per
// company; routing a lead advances the rotation of the rule that took it, under the aggregate's lock.
package distribution

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// ErrInvalid matches every refusal of a rule set.
var ErrInvalid = errors.New("distribution: invalid")

// ErrNotFound is returned when a company has no rules.
var ErrNotFound = errors.New("distribution: rules not found")

// ErrExists is returned when a company's first rule set is added and it has one already (two first writes at once).
var ErrExists = errors.New("distribution: rules exist")

// Input is a rule set as staff write it.
type Input struct {
	Rules []RuleInput
	// CapOpenLeads is the most open leads a member may hold before the rules pass over them; nil is no cap.
	CapOpenLeads *int
	// FallbackMembershipID takes the leads no rule took; "" leaves them in the pool.
	FallbackMembershipID string
	// FirstCallHours is the hours after a lead is assigned within which it is to be called; nil sets no reminder.
	FirstCallHours *int
}

// Rules is a company's rules.
type Rules struct {
	tenantID        tenancy.ID
	items           []Rule
	capOpenLeads    *int
	fallback        string
	firstCallHours  *int
	version         int64
	updatedAt       time.Time
	updatedByMember string
}

// NewRules is a company's first rule set, written by member by.
func NewRules(tenantID tenancy.ID, in Input, by string, now time.Time) (*Rules, error) {
	if _, err := uuid.Parse(tenantID.String()); err != nil {
		return nil, fmt.Errorf("%w: tenant id", ErrInvalid)
	}
	r := &Rules{tenantID: tenantID}
	if err := r.Replace(in, by, now); err != nil {
		return nil, err
	}
	return r, nil
}

// UnmarshalFromDB rebuilds rules from the store without validating them.
func UnmarshalFromDB(tenantID tenancy.ID, items []Rule, capOpenLeads *int, fallback string, firstCallHours *int, version int64, updatedAt time.Time, by string) *Rules {
	return &Rules{tenantID: tenantID, items: items, capOpenLeads: capOpenLeads, fallback: fallback, firstCallHours: firstCallHours, version: version, updatedAt: updatedAt, updatedByMember: by}
}

// Replace is staff's new rule set: every rule's rotation starts again.
func (r *Rules) Replace(in Input, by string, now time.Time) error {
	in = canonicalMembers(in)
	if err := validateInput(in); err != nil {
		return err
	}
	if _, err := uuid.Parse(by); err != nil {
		return fmt.Errorf("%w: written by", ErrInvalid)
	}
	items := make([]Rule, len(in.Rules))
	for i, ri := range in.Rules {
		items[i] = Rule{Kind: ri.Kind, Match: cleanMatch(ri.Match), Members: slices.Clone(ri.Members)}
	}
	r.items, r.capOpenLeads, r.fallback, r.firstCallHours = items, in.CapOpenLeads, in.FallbackMembershipID, in.FirstCallHours
	r.version++
	r.updatedAt, r.updatedByMember = now, by
	return nil
}

// canonicalMembers writes every member id in the one lower-case form Postgres answers (the open-lead counts are keyed by it); an id that
// is no uuid is left for validation to refuse.
func canonicalMembers(in Input) Input {
	canon := func(m string) string {
		if id, err := uuid.Parse(m); err == nil {
			return id.String()
		}
		return m
	}
	rules := make([]RuleInput, len(in.Rules))
	for i, ri := range in.Rules {
		ms := make([]string, len(ri.Members))
		for j, m := range ri.Members {
			ms[j] = canon(m)
		}
		ri.Members = ms
		rules[i] = ri
	}
	in.Rules = rules
	in.FallbackMembershipID = canon(in.FallbackMembershipID)
	return in
}

func validateInput(in Input) error {
	if len(in.Rules) > MaxRules {
		return fieldcheck.Invalid(ErrInvalid, "rules", "too_many", "at most %d rules", MaxRules)
	}
	for i, ri := range in.Rules {
		if err := validateRule(i, ri); err != nil {
			return err
		}
	}
	if in.CapOpenLeads != nil && *in.CapOpenLeads < 1 {
		return fieldcheck.Invalid(ErrInvalid, "cap_open_leads", "too_small", "the cap is at least 1 (leave it out for none)")
	}
	if in.FirstCallHours != nil && (*in.FirstCallHours < 1 || *in.FirstCallHours > MaxFirstCallHours) {
		return fieldcheck.Invalid(ErrInvalid, "first_call_hours", "out_of_range", "first call hours are 1 to %d (leave it out for no reminder)", MaxFirstCallHours)
	}
	if in.FallbackMembershipID != "" {
		if _, err := uuid.Parse(in.FallbackMembershipID); err != nil {
			return fieldcheck.Invalid(ErrInvalid, "fallback_membership_id", "invalid_id", "the fallback is a membership id")
		}
	}
	return nil
}

func cleanMatch(m Match) Match {
	trim := func(in []string) []string {
		out := make([]string, 0, len(in))
		for _, s := range in {
			out = append(out, strings.TrimSpace(s))
		}
		return out
	}
	return Match{PincodePrefixes: trim(m.PincodePrefixes), Districts: trim(m.Districts), States: trim(m.States)}
}

// Pick is who the lead goes to: the first rule, in order, that matches it and has a member under the cap (that member, the rotation
// moving past them); else the fallback member when under the cap; else nobody (ok false: the lead stays in the pool). openLeads is how
// many open leads a member holds now. A member in refused could not take this lead and is passed over.
func (r *Rules) Pick(f LeadFacts, openLeads func(member string) int, refused ...string) (Pick, bool) {
	under := func(m string) bool {
		return !slices.Contains(refused, m) && (r.capOpenLeads == nil || openLeads(m) < *r.capOpenLeads)
	}
	for i := range r.items {
		rule := &r.items[i]
		if !rule.Match.matches(f) {
			continue
		}
		n := len(rule.Members)
		for step := range n {
			at := (rule.Next + step) % n
			if under(rule.Members[at]) {
				rule.Next = (at + 1) % n
				return Pick{Member: rule.Members[at], RuleIndex: i}, true
			}
		}
	}
	if r.fallback != "" && under(r.fallback) {
		return Pick{Member: r.fallback, RuleIndex: FallbackIndex}, true
	}
	return Pick{}, false
}

// TenantID is the company.
func (r *Rules) TenantID() tenancy.ID { return r.tenantID }

// Items are the rules, in order (a copy).
func (r *Rules) Items() []Rule { return slices.Clone(r.items) }

// CapOpenLeads is the cap of open leads per member; nil is none.
func (r *Rules) CapOpenLeads() *int { return r.capOpenLeads }

// FallbackMembershipID is the member who takes what no rule took; "" none.
func (r *Rules) FallbackMembershipID() string { return r.fallback }

// FirstCallHours is the hours within which a newly assigned lead is to be called; nil none.
func (r *Rules) FirstCallHours() *int { return r.firstCallHours }

// Version is how many times the set was written.
func (r *Rules) Version() int64 { return r.version }

// UpdatedAt is when the set was last written.
func (r *Rules) UpdatedAt() time.Time { return r.updatedAt }

// UpdatedByMembershipID is who wrote it last.
func (r *Rules) UpdatedByMembershipID() string { return r.updatedByMember }
