package command

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/bulktransfer"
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
	Reason     string

	LeadIDs      []crmlead.ID    // mode 1: these leads
	FromAssignee string          // mode 2: everything this member holds
	Stages       []crmlead.Stage // mode 2: only these stages (empty = every stage)

	// Limit caps the leads moved by this call: 0 or above MaxBulkLeads means MaxBulkLeads.
	Limit int
	// OnlyAssignedTo is the caller's lead scope as for a single assignment (nil = the company). A lead
	// outside it is skipped as SkipCodeLeadNotFound.
	OnlyAssignedTo []string
	// EligibleAssignee is the W5 check on the target, run once for the whole call.
	EligibleAssignee AssigneeEligibility
}

// BulkSkip is a lead the call did not move and why.
type BulkSkip struct {
	LeadID crmlead.ID
	Code   string
}

// BulkAssignLeadsResult is the answer of one call. Remaining is how many more leads of the source
// member match (mode 2): call again while it is above zero.
type BulkAssignLeadsResult struct {
	BatchID   string
	Assigned  int
	Skipped   []BulkSkip
	Remaining int
}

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
	if cmd.TenantID.IsZero() || cmd.ToAssignee == "" || cmd.ActedBy == "" {
		return BulkAssignLeadsResult{}, errors.New("crm bulk assign: tenant, target and actor required")
	}
	if err := bulktransfer.CheckSelection(len(cmd.LeadIDs), cmd.FromAssignee); err != nil {
		return BulkAssignLeadsResult{}, err
	}
	limit := bulktransfer.Limit(cmd.Limit)
	if cmd.EligibleAssignee != nil {
		ok, err := cmd.EligibleAssignee(ctx, cmd.ToAssignee)
		if err != nil {
			return BulkAssignLeadsResult{}, fmt.Errorf("crm bulk assign: assignee eligibility: %w", err)
		}
		if !ok {
			return BulkAssignLeadsResult{}, ErrAssigneeNotEligible
		}
	}

	ids, remaining, err := h.selectLeads(ctx, cmd, limit)
	if err != nil {
		return BulkAssignLeadsResult{}, err
	}
	out := BulkAssignLeadsResult{BatchID: h.newBatchID(), Remaining: remaining}
	now := h.assign.now()
	err = h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		for _, id := range ids {
			_, err := h.assign.assignWithinTx(ctx, AssignLeadCommand{
				TenantID: cmd.TenantID, LeadID: id, AssigneeMembershipID: cmd.ToAssignee,
				AssignedByMembershipID: cmd.ActedBy, Reason: cmd.Reason,
				OnlyAssignedTo: cmd.OnlyAssignedTo, BatchID: out.BatchID,
			}, now)
			switch {
			case err == nil:
				out.Assigned++
			case errors.Is(err, crmlead.ErrNotFound):
				out.Skipped = append(out.Skipped, BulkSkip{LeadID: id, Code: SkipCodeLeadNotFound})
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
	filter := crmlead.ListFilter{AssigneeMembershipID: cmd.FromAssignee, SelfFilter: cmd.OnlyAssignedTo}
	if len(cmd.Stages) == 1 {
		filter.Stage = cmd.Stages[0]
	}
	return bulktransfer.Pick(cmd.LeadIDs, limit,
		func(cursor pagination.Cursor) (pagination.Page[*crmlead.CrmLead], error) {
			return h.leads.ListPage(ctx, cmd.TenantID, filter, cursor, pagination.MaxPageSize)
		},
		func(l *crmlead.CrmLead) (crmlead.ID, bool) {
			return l.ID(), len(cmd.Stages) <= 1 || slices.Contains(cmd.Stages, l.Stage())
		})
}
