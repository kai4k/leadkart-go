package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Why a report was not moved by [TransferReportsHandler]; the wire codes of the answer.
const (
	// SkipManagerNotEligible: the new manager does not outrank the report, or the link would
	// close a cycle or make the tree deeper than the cap.
	SkipManagerNotEligible = "manager_not_eligible"
	// SkipInsufficientRank: the actor does not outrank the report, or the departed manager is
	// still active and the actor does not outrank them.
	SkipInsufficientRank = "insufficient_rank"
	// SkipForbidden: any other refusal of the single-change rules (the actor is the report, ...).
	SkipForbidden = "forbidden"
)

// TransferReportsCommand moves every direct report of one member to a new manager in one
// call (ADR 0076 L8). The member may be active or inactive: this is the prompt a deactivation
// offers, never an automatic rewrite. It is never required for deactivation.
type TransferReportsCommand struct {
	TenantID         tenant.ID
	FromMembershipID membership.ID
	// NewManagerID is the member the reports move under. Zero means the leaver's effective
	// manager (the nearest active member above them, else the Company Owner).
	NewManagerID membership.ID
	// Reason is why the reports move. It is validated by the port and kept on every row the call
	// writes to the reporting-line history (ADR 0076 L12).
	Reason string
	// Actor is built once by the port via authn.AuthorityFrom; the zero value denies.
	Actor authority.Actor
}

// SkippedReport is a direct report that stayed where it was, and why.
type SkippedReport struct {
	MembershipID membership.ID
	Code         string
}

// TransferReportsResult lists who moved and who did not. A skipped report is not an error:
// the others still moved.
type TransferReportsResult struct {
	// NewManager is who the reports moved under (the default resolved when the caller named none).
	NewManager membership.ID
	Moved      []membership.ID
	Skipped    []SkippedReport
}

// TransferReportsHandler runs the bulk manager change.
type TransferReportsHandler struct {
	w          authorityWriter
	log        reportingLog
	newBatchID func() string
}

// NewTransferReportsHandler wires the handler. `now` is the explicit time source; nil means time.Now.
// One row per moved report goes to `history` in the same transaction, all sharing one batch id
// that newBatchID mints (injected, per the TestArch_HandlersInjectIDFactory discipline).
func NewTransferReportsHandler(uow pg.UnitOfWork, lock AuthorityLocker, m membership.Repository, r role.Repository, p person.Repository, history membership.ReportingHistory, now func() time.Time, newBatchID func() string) TransferReportsHandler {
	if newBatchID == nil {
		panic("command: NewTransferReportsHandler newBatchID required")
	}
	return TransferReportsHandler{
		w:          newAuthorityWriter("NewTransferReportsHandler", uow, lock, m, r, p, now),
		log:        newReportingLog("NewTransferReportsHandler", history),
		newBatchID: newBatchID,
	}
}

// Handle runs under the tenant authority lock, in one transaction. The new manager must be an
// active member of the company other than the leaver (refused for the whole call otherwise:
// 422 manager_not_eligible); each direct report is then decided exactly as a single
// [AssignUserManagerHandler] change would be (rank over the report, an eligible and strictly
// more senior manager, no cycle, no tree deeper than the cap, and no authority over the
// departed manager). A report that fails is skipped with its code, the others move.
func (h TransferReportsHandler) Handle(ctx context.Context, cmd TransferReportsCommand) (TransferReportsResult, error) {
	if cmd.TenantID.IsZero() {
		return TransferReportsResult{}, errors.New("transfer_reports: tenant id required")
	}
	if cmd.FromMembershipID.IsZero() {
		return TransferReportsResult{}, errors.New("transfer_reports: membership id required")
	}
	if !cmd.Actor.Valid() {
		return TransferReportsResult{}, authority.ErrNoAuthority
	}
	if err := checkReason("reason", cmd.Reason); err != nil {
		return TransferReportsResult{}, err
	}
	now := h.w.now()
	var out TransferReportsResult
	err := h.w.locked(ctx, cmd.TenantID, cmd.Actor, now, func(ctx context.Context, actor authority.Actor) error {
		var err error
		out, err = h.transferWithin(ctx, cmd, actor, now)
		return err
	})
	if err != nil {
		return TransferReportsResult{}, translateAuthorityWrite("transfer_reports", err)
	}
	return out, nil
}

// transferWithin is the body of [TransferReportsHandler.Handle] for a caller that already holds
// the tenant authority lock and its transaction (the deactivation that moves a leaver's reports,
// ADR 0077); actor is the fresh actor of that lock.
func (h TransferReportsHandler) transferWithin(ctx context.Context, cmd TransferReportsCommand, actor authority.Actor, now time.Time) (TransferReportsResult, error) {
	plan, err := h.plan(ctx, cmd, actor, now)
	if err != nil {
		return TransferReportsResult{}, err
	}
	// Every decision is made before the first write: nothing a write does can change what a
	// later report's decision read, and a refusal leaves the call untouched.
	out := plan.result
	out.NewManager = plan.newManager
	batch := h.newBatchID()
	rows := make([]membership.ReportingChange, 0, len(plan.movers))
	for _, id := range plan.movers {
		if err := h.w.facts.memberships.UpdateByID(ctx, cmd.TenantID, id, func(m *membership.Membership) (bool, error) {
			prev := m.ReportsTo()
			if err := m.AssignManager(plan.newManager, now); err != nil {
				return false, err
			}
			if prev != plan.newManager {
				rows = append(rows, reportingChange(actor, cmd.TenantID, id, prev, plan.newManager, cmd.Reason, batch, now))
			}
			return true, nil
		}); err != nil {
			return TransferReportsResult{}, err
		}
		out.Moved = append(out.Moved, id)
	}
	return out, h.log.record(ctx, rows...)
}

// transferPlan is every decision of one call, made before anything is written.
type transferPlan struct {
	newManager membership.ID
	movers     []membership.ID
	result     TransferReportsResult // Skipped filled; Moved is filled as the writes land
}

func (h TransferReportsHandler) plan(ctx context.Context, cmd TransferReportsCommand, actor authority.Actor, now time.Time) (transferPlan, error) {
	facts := h.w.facts
	fromM, from, err := facts.memberByID(ctx, cmd.TenantID, cmd.FromMembershipID, now)
	if err != nil {
		return transferPlan{}, err
	}
	newID := cmd.NewManagerID
	if newID.IsZero() {
		if newID, err = h.defaultManager(ctx, cmd.TenantID, fromM, now); err != nil {
			return transferPlan{}, err
		}
	}
	newMgrM, newMgr, err := facts.memberByID(ctx, cmd.TenantID, newID, now)
	switch {
	case errors.Is(err, membership.ErrNotFound):
		return transferPlan{}, fmt.Errorf("%w: manager not found in tenant", authority.ErrManagerNotEligible)
	case err != nil:
		return transferPlan{}, err
	case newMgrM.ID() == fromM.ID():
		return transferPlan{}, fmt.Errorf("%w: the reports cannot move to the member they leave", authority.ErrManagerNotEligible)
	case !newMgr.IsActive():
		return transferPlan{}, fmt.Errorf("%w: manager is not active", authority.ErrManagerNotEligible)
	}

	reports, err := facts.memberships.ListDirectReports(ctx, cmd.TenantID, fromM.ID())
	if err != nil {
		return transferPlan{}, fmt.Errorf("list direct reports: %w", err)
	}
	plan := transferPlan{newManager: newMgrM.ID()}
	for _, r := range reports {
		code, derr := h.decide(ctx, cmd.TenantID, actor, r, from, newMgrM, newMgr, now)
		switch {
		case derr != nil:
			return transferPlan{}, derr
		case code != "":
			plan.result.Skipped = append(plan.result.Skipped, SkippedReport{MembershipID: r.ID(), Code: code})
		default:
			plan.movers = append(plan.movers, r.ID())
		}
	}
	return plan, nil
}

// decide applies the single-change rules to one report. It returns a skip code, or "" when the
// report may move, or an error for a failure that is not a refusal.
func (h TransferReportsHandler) decide(ctx context.Context, tenantID tenant.ID, actor authority.Actor, r *membership.Membership,
	from authority.Member, newMgrM *membership.Membership, newMgr authority.Member, now time.Time) (string, error) {
	sub, err := h.w.facts.member(ctx, tenantID, r, now)
	if err != nil {
		if errors.Is(err, ErrMemberRolesInconsistent) {
			return SkipForbidden, nil
		}
		return "", err
	}
	if err := h.w.facts.rejectManagerCycle(ctx, tenantID, newMgrM, r.ID()); err != nil {
		return skipCode(err)
	}
	return skipCode(actor.MayReplaceManager(sub, newMgr, &from))
}

// skipCode turns a policy answer into the code a skipped report carries; an error that is not a
// refusal of the policy stays an error.
func skipCode(err error) (string, error) {
	switch {
	case err == nil:
		return "", nil
	case errors.Is(err, authority.ErrManagerNotEligible):
		return SkipManagerNotEligible, nil
	case errors.Is(err, authority.ErrInsufficientRank):
		return SkipInsufficientRank, nil
	case errs.Is(err, errs.KindPermissionDenied), errs.Is(err, errs.KindInvalidInput):
		return SkipForbidden, nil
	}
	return "", err
}

// defaultManager is the leaver's effective manager (ADR 0076 H5): the nearest active member
// above them, else an active Company Owner of the company.
func (h TransferReportsHandler) defaultManager(ctx context.Context, tenantID tenant.ID, leaver *membership.Membership, now time.Time) (membership.ID, error) {
	id, found, err := h.w.facts.effectiveManagerID(ctx, tenantID, leaver, now)
	if err != nil {
		return "", err
	}
	if found {
		return id, nil
	}
	owners, err := h.w.facts.owners(ctx, tenantID, now)
	if err != nil {
		return "", err
	}
	active := make([]membership.ID, 0, len(owners))
	for _, o := range owners {
		if o.IsActive() && o.ID() != leaver.ID() {
			active = append(active, o.ID())
		}
	}
	if len(active) == 0 {
		return "", fmt.Errorf("%w: nobody active above the member and no active Company Owner", authority.ErrManagerNotEligible)
	}
	slices.Sort(active) // deterministic: the lowest id
	return active[0], nil
}
