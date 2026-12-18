package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/distribution"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// RoutingFacts is what a lead is routed on: where it is, whether it already has an owner or was lost (an imported customer is a converted lead and is routed like any other), and whether it was ever called.
type RoutingFacts struct {
	Facts    distribution.LeadFacts
	Assigned bool
	Lost     bool
	Called   bool
}

// RoutingFactsReader reads a lead's routing facts; [ErrLeadNotFound] for a lead the company does not have.
type RoutingFactsReader interface {
	RoutingFacts(ctx context.Context, tenantID tenant.ID, leadID crmlead.ID) (RoutingFacts, error)
}

// OpenLeadCounter counts the open leads (not converted, not lost) each of the members holds; a member with none is absent or 0.
type OpenLeadCounter interface {
	OpenLeads(ctx context.Context, tenantID tenant.ID, members []string) (map[string]int, error)
}

// PickRecorder records what the rules decided for a lead (a pick, or nil: no rule took it) and reports whether this call is the one
// that recorded it: a lead is decided once, so a replay finds it recorded.
type PickRecorder interface {
	RecordPick(ctx context.Context, tenantID tenant.ID, leadID crmlead.ID, pick *distribution.Pick, at time.Time) (recorded bool, err error)
}

// RouteLeadCommand is a new lead to route.
type RouteLeadCommand struct {
	TenantID tenant.ID
	LeadID   crmlead.ID
}

// RouteLeadHandler decides who a new, unassigned lead goes to by the company's rules, under the rules' lock (a rotation moves one lead
// at a time), and raises crm.lead_routed.v1: the assignment is the next step, on the lead's own aggregate. A lead is decided once.
type RouteLeadHandler struct {
	uow    pg.TenantUnitOfWork
	rules  distribution.Repository
	facts  RoutingFactsReader
	open   OpenLeadCounter
	picks  PickRecorder
	events ImportEventEnqueuer
	now    func() time.Time
}

// NewRouteLeadHandler wires the handler.
func NewRouteLeadHandler(uow pg.TenantUnitOfWork, rules distribution.Repository, facts RoutingFactsReader, open OpenLeadCounter, picks PickRecorder, events ImportEventEnqueuer, now func() time.Time) RouteLeadHandler {
	if uow == nil || rules == nil || facts == nil || open == nil || picks == nil || events == nil || now == nil {
		panic("command: NewRouteLeadHandler all dependencies required")
	}
	return RouteLeadHandler{uow: uow, rules: rules, facts: facts, open: open, picks: picks, events: events, now: now}
}

// Handle routes the lead. A lead that is gone, assigned already, ended, or of a company with no rules is left alone, writing nothing.
func (h RouteLeadHandler) Handle(ctx context.Context, cmd RouteLeadCommand) error {
	return h.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
		rf, err := h.facts.RoutingFacts(ctx, cmd.TenantID, cmd.LeadID)
		if errors.Is(err, ErrLeadNotFound) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("route lead: facts: %w", err)
		}
		if rf.Assigned || rf.Lost {
			return nil
		}
		err = h.rules.UpdateByID(ctx, cmd.TenantID, func(r *distribution.Rules) (bool, error) {
			return h.decide(ctx, cmd, rf, r)
		})
		if errors.Is(err, distribution.ErrNotFound) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("route lead: %w", err)
		}
		return nil
	})
}

// decide picks, records the pick and raises the event; it answers whether the rules changed (the rotation moved).
func (h RouteLeadHandler) decide(ctx context.Context, cmd RouteLeadCommand, rf RoutingFacts, r *distribution.Rules) (bool, error) {
	members := rulesMembers(r)
	counts, err := h.open.OpenLeads(ctx, cmd.TenantID, members)
	if err != nil {
		return false, fmt.Errorf("count open leads: %w", err)
	}
	pick, ok := r.Pick(rf.Facts, func(m string) int { return counts[m] })
	now := h.now()
	var recorded bool
	if ok {
		recorded, err = h.picks.RecordPick(ctx, cmd.TenantID, cmd.LeadID, &pick, now)
	} else {
		recorded, err = h.picks.RecordPick(ctx, cmd.TenantID, cmd.LeadID, nil, now)
	}
	if err != nil {
		return false, fmt.Errorf("record pick: %w", err)
	}
	if !recorded || !ok {
		return false, nil // decided before (a replay), or nobody: the lead stays in the pool
	}
	tid, errT := uuid.Parse(cmd.TenantID.String())
	lid, errL := uuid.Parse(cmd.LeadID.String())
	mid, errM := uuid.Parse(pick.Member)
	if err := errors.Join(errT, errL, errM); err != nil {
		return false, fmt.Errorf("routed ids: %w", err)
	}
	if err := h.events.EnqueueInTx(ctx, integrationevents.CrmLeadRoutedV1{TenantIDClaim: tid, LeadID: lid, Member: mid, RuleIndex: pick.RuleIndex, OccurredAtUTC: now}); err != nil {
		return false, fmt.Errorf("enqueue routed: %w", err)
	}
	return true, nil
}

// rulesMembers is every member the rules may pick, once.
func rulesMembers(r *distribution.Rules) []string {
	var out []string
	for _, rule := range r.Items() {
		out = append(out, rule.Members...)
	}
	if f := r.FallbackMembershipID(); f != "" {
		out = append(out, f)
	}
	slices.Sort(out)
	return slices.Compact(out)
}
