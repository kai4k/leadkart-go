package ports

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/impersonationrefusal"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// BulkApproveRequest is the body of POST /api/v1/orders/approvals/bulk-approve.
type BulkApproveRequest struct {
	ApprovalIDs []string `json:"approval_ids"`
	Note        string   `json:"note,omitzero"`
}

// BulkApproveSkippedDto is a request the bulk approve left as it was, and why.
type BulkApproveSkippedDto struct {
	ApprovalID string `json:"approval_id"`
	Code       string `json:"code"`
}

// BulkApproveResponse is how many requests were approved and the ones skipped.
type BulkApproveResponse struct {
	Approved int                     `json:"approved"`
	Skipped  []BulkApproveSkippedDto `json:"skipped"`
}

// parseBulkApprove reads a bulk approve body, each request once, or writes the 400 that names what is wrong.
func parseBulkApprove(w http.ResponseWriter, r *http.Request) ([]approval.ID, string, bool) {
	var req BulkApproveRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
		return nil, "", false
	}
	if len(req.ApprovalIDs) == 0 {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidSelection, "name at least one approval request")
		return nil, "", false
	}
	seen := make(map[string]bool, len(req.ApprovalIDs))
	ids := make([]approval.ID, 0, len(req.ApprovalIDs))
	for _, raw := range req.ApprovalIDs {
		id, ok := authn.CanonicalID(raw)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidApprovalID, "approval_ids must be UUIDs")
			return nil, "", false
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, approval.ID(id))
		}
	}
	if len(ids) > command.MaxBulkApprovals {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeTooManyApprovals, "at most 50 approval requests per call")
		return nil, "", false
	}
	return ids, req.Note, true
}

// bulkApproveSkipCode is why one request was left: not_pending, approval_not_found or not_decider,
// else the code the single approve answers for the same refusal.
func bulkApproveSkipCode(err error) string {
	switch {
	case errors.Is(err, approval.ErrInvalidTransition), errors.Is(err, quotation.ErrInvalidTransition):
		return errCodeNotPending
	case errors.Is(err, approval.ErrNotFound), errors.Is(err, approval.ErrNotAbove):
		return errCodeApprovalNotFound
	case errors.Is(err, approval.ErrSelfDecision), errors.Is(err, approval.ErrNotSenior),
		errors.Is(err, approval.ErrNotPermitted), errors.Is(err, approval.ErrOverDeciderLimit),
		errors.Is(err, impersonationrefusal.Err):
		return errCodeNotDecider
	}
	if a, ok := approvalRefusalOf(err); ok {
		return a.code
	}
	return errCodeInternalError
}

// handleBulkApprove is POST /api/v1/orders/approvals/bulk-approve.
func handleBulkApprove(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		ids, note, ok := parseBulkApprove(w, r)
		if !ok {
			return
		}
		res, err := a.Commands.BulkApprove.Handle(r.Context(), command.BulkApproveCommand{
			TenantID: tid, RequestIDs: ids, Note: note, Caller: CallerOf(r),
		})
		if te, isText := textlimit.Of(err); isText {
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, te.Code(), te.Error())
			return
		}
		if err != nil {
			mapApproval(w, log, r, err, "bulk approve")
			return
		}
		out := BulkApproveResponse{Approved: len(res.Approved), Skipped: make([]BulkApproveSkippedDto, 0, len(res.Skipped))}
		for _, s := range res.Skipped {
			out.Skipped = append(out.Skipped, BulkApproveSkippedDto{ApprovalID: s.ID.String(), Code: bulkApproveSkipCode(s.Reason)})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}
