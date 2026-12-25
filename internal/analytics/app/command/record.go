// Package command holds the analytics write use cases.
package command

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/analytics/domain/activity"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// RecordFactsCommand stores what one event said.
type RecordFactsCommand struct {
	TenantID tenancy.ID
	Facts    []activity.Fact
}

// RecordFactsHandler stores facts; a fact already stored is left as it is, so a redelivered or
// replayed event changes no total.
type RecordFactsHandler struct{ store activity.Store }

// NewRecordFactsHandler wires the handler.
func NewRecordFactsHandler(store activity.Store) RecordFactsHandler {
	if store == nil {
		panic("command: NewRecordFactsHandler store required")
	}
	return RecordFactsHandler{store: store}
}

// Handle records the facts.
func (h RecordFactsHandler) Handle(ctx context.Context, cmd RecordFactsCommand) error {
	if len(cmd.Facts) == 0 {
		return nil
	}
	for _, f := range cmd.Facts {
		if err := f.Validate(); err != nil {
			return err
		}
	}
	return h.store.AddMany(ctx, cmd.TenantID, cmd.Facts)
}
