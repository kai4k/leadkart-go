package command

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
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
	TenantID    tenancy.ID
	Notes       []BulkDispatchNote
	RequestedBy memberid.ID
}

// SkippedNote is a note a bulk dispatch left as it was, with the refusal or failure.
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

// Handle requests each note's dispatch. A note whose request fails, refused or not, is skipped with its error:
// the notes already asked stay asked and are always answered. It takes no command claim (ADR 0031): a resend
// asks the rest, and a note already dispatching on the same docket is counted and starts nothing.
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
		if err != nil {
			out.Skipped = append(out.Skipped, SkippedNote{ID: n.ConsignmentNoteID, Reason: err})
			continue
		}
		out.Dispatched++
	}
	return out, nil
}
