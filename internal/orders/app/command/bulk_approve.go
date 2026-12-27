package command

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/impersonationrefusal"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/writeoff"
)

// MaxBulkApprovals is the most requests one bulk approve takes.
const MaxBulkApprovals = 50

// BulkApproveCommand approves the selected requests.
type BulkApproveCommand struct {
	TenantID   tenancy.ID
	RequestIDs []approval.ID
	Note       string // optional, kept on every request approved
	Caller     Caller
}

// SkippedApproval is a request the bulk approve left as it was, and the refusal that says why.
type SkippedApproval struct {
	ID     approval.ID
	Reason error
}

// BulkApproveResult is what a bulk approve did, in the order the requests were given.
type BulkApproveResult struct {
	Approved []approval.ID
	Skipped  []SkippedApproval
}

// BulkApproveHandler runs [DecideApprovalHandler] once for each request, so each is its own
// transaction and audit row and a refused one leaves the others to go through.
type BulkApproveHandler struct {
	decide DecideApprovalHandler
}

// NewBulkApproveHandler wires the handler.
func NewBulkApproveHandler(decide DecideApprovalHandler) BulkApproveHandler {
	return BulkApproveHandler{decide: decide}
}

// approvalRefusals are the answers one request's decision can give; anything else is a fault and
// ends the run.
var approvalRefusals = []error{
	approval.ErrNotFound, approval.ErrInvalidTransition, approval.ErrSelfDecision, approval.ErrNotSenior,
	approval.ErrNotAbove, approval.ErrNotPermitted, approval.ErrOverDeciderLimit,
	approval.ErrInvalid, quotation.ErrNotFound, quotation.ErrInvalidTransition, receivable.ErrOpening,
	writeoff.ErrExceedsOutstanding, writeoff.ErrTooMany, writeoff.ErrInvalid, ErrInvoiceNotFound, ErrWriteOffOutlived,
}

// Handle approves each distinct request once. A note that may not be stored refuses the whole run.
func (h BulkApproveHandler) Handle(ctx context.Context, cmd BulkApproveCommand) (BulkApproveResult, error) {
	note, err := approval.CheckNote(cmd.Note)
	if err != nil {
		return BulkApproveResult{}, fmt.Errorf("orders bulk_approve: %w", err)
	}
	var res BulkApproveResult
	seen := make(map[approval.ID]bool, len(cmd.RequestIDs))
	for _, id := range cmd.RequestIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		if err := ctx.Err(); err != nil {
			return BulkApproveResult{}, fmt.Errorf("orders bulk_approve: %w", err)
		}
		err := h.decide.Handle(ctx, DecideApprovalCommand{
			TenantID: cmd.TenantID, RequestID: id, Action: ActionApprove, Reason: note, Caller: cmd.Caller,
		})
		switch {
		case err == nil:
			res.Approved = append(res.Approved, id)
		case isApprovalRefusal(err):
			res.Skipped = append(res.Skipped, SkippedApproval{ID: id, Reason: err})
		default:
			return BulkApproveResult{}, fmt.Errorf("orders bulk_approve: %w", err)
		}
	}
	return res, nil
}

func isApprovalRefusal(err error) bool {
	if errors.Is(err, impersonationrefusal.Err) {
		return true
	}
	for _, target := range approvalRefusals {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}
