package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// How a handover chose its receiver (ADR 0077); the strings are the wire values of the result.
const (
	HandoverChosenManager  = "manager"
	HandoverChosenMember   = "member"
	HandoverChosenAuto     = "auto"
	HandoverChosenFallback = "fallback"
)

// OutboxEnqueuer writes integration events no aggregate carries, in the active unit of work.
type OutboxEnqueuer interface {
	EnqueueInTx(ctx context.Context, events ...integrationevents.Event) error
}

// MemberHandoverCommand moves every lead a deactivated member holds, as the plan their
// deactivation carried (ADR 0077). To is manager, member or auto; Target is the receiver for
// manager and member and the fallback for auto; Candidates are the teammates auto picks the
// lightest-loaded from (identity resolved them: they hold crm.leads.manage).
type MemberHandoverCommand struct {
	TenantID    tenant.ID
	HandoverID  uuid.UUID
	FromMember  string
	To          string
	Target      string
	Candidates  []string
	RequestedBy string // the admin who deactivated; empty when platform staff did
	// OperatorPersonID is the platform person who deactivated, set when RequestedBy is empty: the moves
	// are stamped with it, never with the leaver (ADR 0077).
	OperatorPersonID string
	Reason           string
	At               time.Time
}

// MemberHandoverHandler runs the handover of a leaver's leads: it picks the receiver, moves
// every lead (stage by stage in bulks of [MaxBulkLeads], one transaction each, reminders
// following their lead), and reports the result on the outbox. It is replay-safe: a bulk call
// moves only what the leaver still holds, so a redelivery finds nothing left to do.
type MemberHandoverHandler struct {
	bulk     BulkAssignLeadsHandler
	holdings crmlead.HoldingsReader
	uow      pg.UnitOfWork
	enqueuer OutboxEnqueuer
}

// NewMemberHandoverHandler wires the handler.
func NewMemberHandoverHandler(bulk BulkAssignLeadsHandler, holdings crmlead.HoldingsReader, uow pg.UnitOfWork, enqueuer OutboxEnqueuer) MemberHandoverHandler {
	if holdings == nil || uow == nil || enqueuer == nil {
		panic("command: NewMemberHandoverHandler holdings, uow and enqueuer required")
	}
	return MemberHandoverHandler{bulk: bulk, holdings: holdings, uow: uow, enqueuer: enqueuer}
}

// Handle moves the leads and records the outcome. A receiver that cannot take the work (it left
// in the meantime) falls back to the plan's target, and then to leaving the leads where they are
// under the team lead's custody: the result says so (chosen fallback, remaining > 0).
func (h MemberHandoverHandler) Handle(ctx context.Context, cmd MemberHandoverCommand) error {
	if cmd.TenantID.IsZero() || cmd.FromMember == "" || cmd.HandoverID == uuid.Nil {
		return errors.New("crm member handover: tenant, handover and member required")
	}
	chosen := cmd.To
	receiver := cmd.Target
	if cmd.To == HandoverChosenAuto {
		picked, err := h.lightest(ctx, cmd.TenantID, cmd.Candidates, cmd.FromMember)
		if err != nil {
			return err
		}
		if picked == "" {
			chosen = HandoverChosenManager // nobody qualifies: the team lead takes it
		} else {
			receiver = picked
		}
	}
	assigned, err := 0, ErrAssigneeNotEligible // nobody may take the work: it stays where it is
	if receiver != "" {
		assigned, err = h.moveAll(ctx, cmd, receiver)
	}
	if errors.Is(err, ErrAssigneeNotEligible) && receiver != cmd.Target && cmd.Target != "" {
		chosen, receiver = HandoverChosenManager, cmd.Target
		assigned, err = h.moveAll(ctx, cmd, receiver)
	}
	if errors.Is(err, ErrAssigneeNotEligible) {
		chosen, receiver = HandoverChosenFallback, ""
		assigned, err = 0, nil
	}
	if err != nil {
		return err
	}
	left, err := h.openOrAll(ctx, cmd.TenantID, cmd.FromMember)
	if err != nil {
		return err
	}
	ev := integrationevents.CrmLeadsHandedOverV1{
		HandoverID: cmd.HandoverID, Chosen: chosen, Assigned: assigned, Remaining: left, OccurredAtUTC: cmd.At.UTC(),
	}
	for _, f := range []struct {
		raw string
		dst *uuid.UUID
	}{{cmd.TenantID.String(), &ev.TenantIDClaim}, {cmd.FromMember, &ev.FromMembershipID}, {receiver, &ev.TargetMembershipID}} {
		if f.raw == "" {
			continue
		}
		id, perr := uuid.Parse(f.raw)
		if perr != nil {
			return fmt.Errorf("crm member handover: parse id %q: %w", f.raw, perr)
		}
		*f.dst = id
	}
	return h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return h.enqueuer.EnqueueInTx(ctx, ev)
	})
}

// moveAll bulk-assigns until the leaver holds nothing a call can move.
func (h MemberHandoverHandler) moveAll(ctx context.Context, cmd MemberHandoverCommand, receiver string) (int, error) {
	if cmd.RequestedBy == "" && cmd.OperatorPersonID == "" {
		return 0, errors.New("crm member handover: the deactivating member or operator is required")
	}
	total := 0
	for {
		res, err := h.bulk.Handle(ctx, BulkAssignLeadsCommand{
			TenantID: cmd.TenantID, ToAssignee: receiver, ActedBy: cmd.RequestedBy, ActOperatorID: cmd.OperatorPersonID, Reason: cmd.Reason,
			FromAssignee: cmd.FromMember, Scope: leadscope.All(), BatchID: cmd.HandoverID.String(),
		})
		if err != nil {
			return total, err
		}
		total += res.Assigned
		if res.Remaining == 0 || res.Assigned == 0 {
			return total, nil
		}
	}
}

// lightest is the candidate holding the fewest open (non-terminal) leads; ties go to the lowest
// id so a redelivery chooses the same member. "" when there are no candidates.
func (h MemberHandoverHandler) lightest(ctx context.Context, tid tenant.ID, candidates []string, leaver string) (string, error) {
	best, bestLoad, bestLast := "", 0, time.Time{}
	for _, c := range slices.Sorted(slices.Values(candidates)) { // sorted: a redelivery chooses the same member
		if c == leaver {
			continue
		}
		hold, err := h.holdings.HoldingsOf(ctx, tid, c)
		if err != nil {
			return "", fmt.Errorf("crm member handover: load of %s: %w", c, err)
		}
		load := 0
		for stage, n := range hold.LeadsByStage {
			if !crmlead.Stage(stage).IsTerminal() {
				load += n
			}
		}
		// fewest open leads; on a tie, the member who was last given a lead longest ago (never = longest)
		if best == "" || load < bestLoad || (load == bestLoad && hold.LastAssignedAt.Before(bestLast)) {
			best, bestLoad, bestLast = c, load, hold.LastAssignedAt
		}
	}
	return best, nil
}

// openOrAll is how many leads the member still holds, any stage (what stayed behind).
func (h MemberHandoverHandler) openOrAll(ctx context.Context, tid tenant.ID, member string) (int, error) {
	hold, err := h.holdings.HoldingsOf(ctx, tid, member)
	if err != nil {
		return 0, fmt.Errorf("crm member handover: holdings of %s: %w", member, err)
	}
	n := 0
	for _, c := range hold.LeadsByStage {
		n += c
	}
	return n, nil
}
