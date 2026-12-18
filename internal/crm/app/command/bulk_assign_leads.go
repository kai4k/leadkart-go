package command

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/bulktransfer"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// MaxBulkLeads is the most leads one bulk call moves (ADR 0076 L6): one transaction, bounded.
const MaxBulkLeads = bulktransfer.Max

// ErrBulkSelection surfaces when a bulk call names neither lead ids nor a source member, or both.
var ErrBulkSelection = bulktransfer.ErrSelection

// SkipCodeLeadNotFound marks a lead the caller may not see (or that does not exist): skipped, not
// failed, and indistinguishable between the two (ADR 0076 V10).
const SkipCodeLeadNotFound = "lead_not_found"

// BulkAssignLeadsCommand transfers leads to one member: either the listed leads, or everything the
// source member holds (optionally only some stages), in any stage including converted and lost
// (ADR 0076 L6, W6).
type BulkAssignLeadsCommand struct {
	TenantID   tenant.ID
	ToAssignee string
	ActedBy    string
	// ActOperatorID is the platform person behind a call made by platform staff, who has no member
	// of this company to stamp: set instead of ActedBy (ADR 0077).
	ActOperatorID string
	Reason        string

	LeadIDs      []crmlead.ID    // mode 1: these leads
	FromAssignee string          // mode 2: everything this member holds
	Stages       []crmlead.Stage // mode 2: only these stages (empty = every stage)
	// FromBatch is mode 3, "assign the whole book": every lead one earlier call or handover moved
	// (the batch id its history rows share), whoever holds it now; Stages narrows it as in mode 2.
	FromBatch string

	// BatchID, when set, is the id the call's history rows and events share, instead of a fresh one:
	// a leaver's handover id, so every lead of the handover (over several calls) is one batch.
	BatchID string
	// Handover marks the call as a leaver's hand-over (BatchID is its id): see AssignLeadCommand.Handover.
	Handover bool

	// Limit caps the leads moved by this call: 0 or above MaxBulkLeads means MaxBulkLeads.
	Limit int
	// OnlyAssignedTo is the caller's lead scope as for a single assignment (nil = the company). A lead
	// outside it is skipped as SkipCodeLeadNotFound.
	OnlyAssignedTo []string
	// Scope is the caller's lead scope: the target must pass [assigneeRule] inside it (W5), checked
	// once for the whole call and never skipped; the zero Scope assigns to nobody.
	Scope leadscope.Scope
}

// SkipCodeLeadMoved marks a lead that left the source member between the selection and its turn
// (mode 2): someone else's assignment wins, the bulk call does not pull it back.
const SkipCodeLeadMoved = "lead_moved"

// BulkSkip is a lead the call did not move and why: the one skip shape of every bulk transfer.
type BulkSkip = bulktransfer.Skip[crmlead.ID]

// BulkAssignLeadsResult is the answer of one call, the one result shape of every bulk transfer.
type BulkAssignLeadsResult = bulktransfer.Result[crmlead.ID]

// BulkAssignLeadsHandler runs the bulk transfer in ONE transaction: each lead goes through the same
// single-lead assignment (scope, history row, reminders), the history rows share a batch id.
type BulkAssignLeadsHandler struct {
	assign     AssignLeadHandler
	leads      crmlead.Repository
	uow        pg.UnitOfWork
	newBatchID func() string
}

// NewBulkAssignLeadsHandler wires the handler. newBatchID mints the batch id the history rows share.
func NewBulkAssignLeadsHandler(assign AssignLeadHandler, leads crmlead.Repository, uow pg.UnitOfWork, newBatchID func() string) BulkAssignLeadsHandler {
	if leads == nil {
		panic("command: NewBulkAssignLeadsHandler leads repository required")
	}
	if uow == nil {
		panic("command: NewBulkAssignLeadsHandler uow required")
	}
	if newBatchID == nil {
		panic("command: NewBulkAssignLeadsHandler newBatchID required")
	}
	return BulkAssignLeadsHandler{assign: assign, leads: leads, uow: uow, newBatchID: newBatchID}
}

// Handle moves the leads. An ineligible target is [ErrAssigneeNotEligible] for the whole call.
func (h BulkAssignLeadsHandler) Handle(ctx context.Context, cmd BulkAssignLeadsCommand) (BulkAssignLeadsResult, error) {
	if cmd.TenantID.IsZero() || cmd.ToAssignee == "" || (cmd.ActedBy == "" && cmd.ActOperatorID == "") {
		return BulkAssignLeadsResult{}, errors.New("crm bulk assign: tenant, target and actor required")
	}
	if cmd.FromBatch != "" {
		if len(cmd.LeadIDs) > 0 || cmd.FromAssignee != "" {
			return BulkAssignLeadsResult{}, ErrBulkSelection
		}
	} else if err := bulktransfer.CheckSelection(len(cmd.LeadIDs), cmd.FromAssignee); err != nil {
		return BulkAssignLeadsResult{}, err
	}
	limit := bulktransfer.Limit(cmd.Limit)
	ok, err := assigneeRule(h.assign.members, cmd.Scope, cmd.TenantID)(ctx, cmd.ToAssignee)
	if err != nil {
		return BulkAssignLeadsResult{}, fmt.Errorf("crm bulk assign: assignee eligibility: %w", err)
	}
	if !ok {
		return BulkAssignLeadsResult{}, ErrAssigneeNotEligible
	}
	checked := func(context.Context, string) (bool, error) { return true, nil } // the one check above

	ids, remaining, err := h.selectLeads(ctx, cmd, limit)
	if err != nil {
		return BulkAssignLeadsResult{}, err
	}
	// Lock order: every call takes its leads in id order, so two overlapping calls queue instead
	// of deadlocking (40P01).
	slices.Sort(ids)
	out := BulkAssignLeadsResult{BatchID: cmp.Or(cmd.BatchID, h.newBatchID()), Remaining: remaining}
	now := h.assign.now()
	err = h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		for _, id := range ids {
			_, err := h.assign.assignWithinTx(ctx, AssignLeadCommand{
				TenantID: cmd.TenantID, LeadID: id, AssigneeMembershipID: cmd.ToAssignee,
				AssignedByMembershipID: cmd.ActedBy, ActOperatorID: cmd.ActOperatorID, Reason: cmd.Reason,
				OnlyAssignedTo: cmd.OnlyAssignedTo, BatchID: out.BatchID, Handover: cmd.Handover && cmd.BatchID != "", ExpectedAssignee: cmd.FromAssignee,
			}, checked, now)
			switch {
			case err == nil:
				out.Assigned++
			case errors.Is(err, crmlead.ErrNotFound):
				out.Skipped = append(out.Skipped, BulkSkip{ID: id, Code: SkipCodeLeadNotFound})
			case errors.Is(err, ErrLeadMoved):
				out.Skipped = append(out.Skipped, BulkSkip{ID: id, Code: SkipCodeLeadMoved})
			default:
				return err
			}
		}
		return nil
	})
	if err != nil {
		return BulkAssignLeadsResult{}, mapAssignError(err)
	}
	return out, nil
}

// selectLeads picks the leads of this call and, for "everything of member A", how many more match.
func (h BulkAssignLeadsHandler) selectLeads(ctx context.Context, cmd BulkAssignLeadsCommand, limit int) (ids []crmlead.ID, remaining int, err error) {
	// The stages narrow the list query itself (stage = ANY), so a member's whole book is never
	// paged through to find a few leads.
	owner := crmlead.OwnerFilterOf(cmd.OnlyAssignedTo)
	if cmd.FromAssignee != "" {
		owner = owner.Intersect(crmlead.OwnerFilter{Restricted: true, Members: []string{cmd.FromAssignee}})
	}
	filter := crmlead.ListFilter{Owner: owner, BatchID: cmd.FromBatch, Stages: cmd.Stages}
	return bulktransfer.Pick(cmd.LeadIDs, limit, pagination.BindTenant(pagination.ListCrmLeadsBulk, cmd.TenantID),
		func(cursor pagination.Cursor) (pagination.Page[*crmlead.CrmLead], error) {
			return h.leads.ListPage(ctx, cmd.TenantID, filter, cursor, pagination.MaxPageSize)
		},
		// a batch's leads stay in the batch after they move, so the ones the target already holds are
		// not left to do: the caller repeats while remaining is above zero
		func(l *crmlead.CrmLead) (crmlead.ID, bool) {
			return l.ID(), cmd.FromBatch == "" || l.AssigneeMembershipID() != cmd.ToAssignee
		})
}
