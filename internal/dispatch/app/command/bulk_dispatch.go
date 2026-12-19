package command

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// MaxBulkDispatch is the most consignment notes one bulk call takes.
const MaxBulkDispatch = 100

// ErrBulkTooManyNotes is a bulk dispatch naming more than [MaxBulkDispatch].
var ErrBulkTooManyNotes = fmt.Errorf("%w: at most %d consignment notes per call", consignmentnote.ErrInvalid, MaxBulkDispatch)

// BulkDispatchNote is one note of a bulk call with the docket its carrier gave it.
type BulkDispatchNote struct {
	ConsignmentNoteID consignmentnote.ID
	DocketNumber      string
}

// BulkDispatchCommand asks to dispatch each named note.
type BulkDispatchCommand struct {
	TenantID    tenant.ID
	Notes       []BulkDispatchNote
	RequestedBy membership.ID
}

// SkippedNote is a note a bulk dispatch left as it was, with the refusal.
type SkippedNote struct {
	ID     consignmentnote.ID
	Reason error
}

// BulkDispatchResult counts the notes whose dispatch was accepted and names the skipped ones.
type BulkDispatchResult struct {
	Dispatched int
	Skipped    []SkippedNote
}

// BulkDispatchHandler runs the single dispatch request over many notes: each in its own transaction, so
// each starts its own saga.
type BulkDispatchHandler struct {
	request RequestDispatchHandler
}

// NewBulkDispatchHandler wires the handler.
func NewBulkDispatchHandler(request RequestDispatchHandler) BulkDispatchHandler {
	return BulkDispatchHandler{request: request}
}

// Handle requests each note's dispatch. A note the single request refuses is skipped. Any other failure
// stops the call: the notes already asked stay asked, and the call can be sent again (the same docket
// starts nothing twice).
func (h BulkDispatchHandler) Handle(ctx context.Context, cmd BulkDispatchCommand) (BulkDispatchResult, error) {
	var out BulkDispatchResult
	if len(cmd.Notes) > MaxBulkDispatch {
		return out, ErrBulkTooManyNotes
	}
	for _, n := range cmd.Notes {
		err := h.request.Handle(ctx, RequestDispatchCommand{
			TenantID: cmd.TenantID, ConsignmentNoteID: n.ConsignmentNoteID,
			DocketNumber: n.DocketNumber, RequestedBy: cmd.RequestedBy,
		})
		switch {
		case err == nil:
			out.Dispatched++
		case dispatchRefused(err):
			out.Skipped = append(out.Skipped, SkippedNote{ID: n.ConsignmentNoteID, Reason: err})
		default:
			return out, fmt.Errorf("bulk dispatch %s: %w", n.ConsignmentNoteID, err)
		}
	}
	return out, nil
}

// dispatchRefused reports whether err is a refusal of this one note, as opposed to a failure of the call.
func dispatchRefused(err error) bool {
	var missing *completeness.MissingError
	return errors.As(err, &missing) ||
		errors.Is(err, consignmentnote.ErrNotFound) ||
		errors.Is(err, consignmentnote.ErrInvalid) ||
		errors.Is(err, consignmentnote.ErrInvalidTransition) ||
		errors.Is(err, consignmentnote.ErrDispatchInProgress)
}
