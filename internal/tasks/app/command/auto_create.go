package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// ----- AutoCompleteBySource ------------------------------------------------

// AutoCompleteBySourceCommand resolves the OPEN work item linked to
// the supplied source pair (if any) and Completes it. Used by the
// cheque follow-up auto-complete flow
// per BRD §6.8.
//
// No-op when no open work item exists for the source pair (returns
// nil error with WorkItemID="").
type AutoCompleteBySourceCommand struct {
	TenantID         tenant.ID
	SourceEntityType string
	SourceEntityID   string
	ActorID          string
}

// AutoCompleteBySourceResult signals whether a row was completed.
type AutoCompleteBySourceResult struct {
	WorkItemID workitem.ID
	NoMatch    bool
}

// AutoCompleteBySourceHandler runs the auto-complete flow.
type AutoCompleteBySourceHandler struct {
	repo workitem.Repository
	now  func() time.Time
}

// NewAutoCompleteBySourceHandler wires the handler.
func NewAutoCompleteBySourceHandler(repo workitem.Repository, now func() time.Time) AutoCompleteBySourceHandler {
	if repo == nil {
		panic("command: NewAutoCompleteBySourceHandler repo required")
	}
	if now == nil {
		panic("command: NewAutoCompleteBySourceHandler now required")
	}
	return AutoCompleteBySourceHandler{repo: repo, now: now}
}

// Handle resolves + completes the matching work item; returns
// NoMatch=true if none exists.
func (h AutoCompleteBySourceHandler) Handle(ctx context.Context, cmd AutoCompleteBySourceCommand) (AutoCompleteBySourceResult, error) {
	if cmd.TenantID.IsZero() {
		return AutoCompleteBySourceResult{}, errors.New("tasks auto_complete: tenant id required")
	}
	if cmd.SourceEntityType == "" || cmd.SourceEntityID == "" {
		return AutoCompleteBySourceResult{}, errors.New("tasks auto_complete: source pair required")
	}
	if cmd.ActorID == "" {
		return AutoCompleteBySourceResult{}, errors.New("tasks auto_complete: actor id required")
	}
	w, err := h.repo.GetOpenBySource(ctx, cmd.TenantID, cmd.SourceEntityType, cmd.SourceEntityID)
	if err != nil {
		if errors.Is(err, workitem.ErrNotFound) {
			return AutoCompleteBySourceResult{NoMatch: true}, nil
		}
		return AutoCompleteBySourceResult{}, fmt.Errorf("tasks auto_complete: lookup: %w", err)
	}
	now := h.now()
	err = h.repo.UpdateByID(ctx, cmd.TenantID, w.ID(), func(wi *workitem.WorkItem) (bool, error) {
		old := wi.State()
		if err := wi.Complete(cmd.ActorID, now); err != nil {
			return false, err
		}
		if wi.State() == old {
			return false, nil
		}
		return true, nil
	})
	if err != nil {
		return AutoCompleteBySourceResult{}, mapErr(err)
	}
	return AutoCompleteBySourceResult{WorkItemID: w.ID()}, nil
}
