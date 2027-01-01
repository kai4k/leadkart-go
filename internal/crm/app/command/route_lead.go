package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/distribution"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
)

// RoutingFacts is what a lead is routed on: where it is, whether it already has an owner or was lost (an imported customer is a converted lead and is routed like any other), and whether it was ever called.
type RoutingFacts struct {
	Facts    distribution.LeadFacts
	Assigned bool
	Lost     bool
	Called   bool
	// AwaitingOwner: an imported customer waits for the member its workbook named (lane OW); only that member arriving gives it an owner.
	AwaitingOwner bool
}

// RoutingFactsReader reads a lead's routing facts; [ErrLeadNotFound] for a lead the company does not have.
type RoutingFactsReader interface {
	RoutingFacts(ctx context.Context, tenantID tenancy.ID, leadID crmlead.ID) (RoutingFacts, error)
}

// OpenLeadCounter counts the open leads (not converted, not lost) each of the members holds; a member with none is absent or 0.
type OpenLeadCounter interface {
	OpenLeads(ctx context.Context, tenantID tenancy.ID, members []string) (map[string]int, error)
}

// PickRecorder records what the rules decided for a lead. RecordPick (a pick, or nil: no rule took it) reports whether this call is
// the one that recorded it: a lead is decided once, so a replay finds it recorded. ReleasePick frees a pick whose assignment was
// refused, answering every member the lead has refused; released is false when the pick is no longer that member's. RepickLead gives
// a released lead its next pick.
type PickRecorder interface {
	RecordPick(ctx context.Context, tenantID tenancy.ID, leadID crmlead.ID, pick *distribution.Pick, at time.Time) (recorded bool, err error)
	ReleasePick(ctx context.Context, tenantID tenancy.ID, leadID crmlead.ID, member string) (refused []string, released bool, err error)
	RepickLead(ctx context.Context, tenantID tenancy.ID, leadID crmlead.ID, pick distribution.Pick, at time.Time) error
}

// RouteLeadCommand is a new lead to route.
type RouteLeadCommand struct {
	TenantID tenancy.ID
	LeadID   crmlead.ID
	// ImportID is the import that landed the lead, empty for any other; the assignment rides it as its batch.
	ImportID string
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
	return h.route(ctx, cmd, "")
}

// Reroute releases the pick of a member who could not take the lead and decides again without the members who refused it.
func (h RouteLeadHandler) Reroute(ctx context.Context, cmd RouteLeadCommand, refused string) error {
	return h.route(ctx, cmd, refused)
}

// route decides a lead: its first decision, or with refused the one that follows a refusal.
func (h RouteLeadHandler) route(ctx context.Context, cmd RouteLeadCommand, refused string) error {
	return h.uow.WithinTenantTx(ctx, tenancy.ID(cmd.TenantID), func(ctx context.Context) error {
		rf, err := h.facts.RoutingFacts(ctx, cmd.TenantID, cmd.LeadID)
		if errors.Is(err, ErrLeadNotFound) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("route lead: facts: %w", err)
		}
		if rf.Assigned || rf.Lost || rf.AwaitingOwner {
			return nil
		}
		err = h.rules.UpdateByID(ctx, cmd.TenantID, func(r *distribution.Rules) (bool, error) {
			return h.decide(ctx, cmd, rf, r, refused)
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
func (h RouteLeadHandler) decide(ctx context.Context, cmd RouteLeadCommand, rf RoutingFacts, r *distribution.Rules, refused string) (bool, error) {
	var excluded []string
	if refused != "" {
		all, released, err := h.picks.ReleasePick(ctx, cmd.TenantID, cmd.LeadID, refused)
		if err != nil {
			return false, fmt.Errorf("release pick: %w", err)
		}
		if !released {
			return false, nil // a replay of this refusal
		}
		excluded = all
	}
	counts, err := h.open.OpenLeads(ctx, cmd.TenantID, rulesMembers(r))
	if err != nil {
		return false, fmt.Errorf("count open leads: %w", err)
	}
	pick, ok := r.Pick(rf.Facts, func(m string) int { return counts[m] }, excluded...)
	now := h.now()
	switch {
	case refused == "":
		var chosen *distribution.Pick
		if ok {
			chosen = &pick
		}
		recorded, err := h.picks.RecordPick(ctx, cmd.TenantID, cmd.LeadID, chosen, now)
		if err != nil {
			return false, fmt.Errorf("record pick: %w", err)
		}
		if !recorded {
			return false, nil // decided before (a replay)
		}
	case ok:
		if err := h.picks.RepickLead(ctx, cmd.TenantID, cmd.LeadID, pick, now); err != nil {
			return false, fmt.Errorf("repick: %w", err)
		}
	}
	if !ok {
		return false, nil // nobody: the lead stays in the pool
	}
	tid, errT := uuid.Parse(cmd.TenantID.String())
	lid, errL := uuid.Parse(cmd.LeadID.String())
	mid, errM := uuid.Parse(pick.Member)
	if err := errors.Join(errT, errL, errM); err != nil {
		return false, fmt.Errorf("routed ids: %w", err)
	}
	batch, errB := optionalUUID(cmd.ImportID)
	if errB != nil {
		return false, fmt.Errorf("routed import id: %w", errB)
	}
	if err := h.events.EnqueueInTx(ctx, integrationevents.CrmLeadRoutedV1{TenantIDClaim: tid, LeadID: lid, Member: mid, RuleIndex: pick.RuleIndex, BatchID: batch, OccurredAtUTC: now}); err != nil {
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

// optionalUUID is the zero uuid for "" and the parsed one otherwise.
func optionalUUID(s string) (uuid.UUID, error) {
	if s == "" {
		return uuid.Nil, nil
	}
	return uuid.Parse(s)
}
