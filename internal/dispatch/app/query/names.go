package query

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Option configures a note read handler.
type Option func(*noteNames)

// WithNames wires what names a note's order (its human number, from Orders) and the order's customer
// (the lead's contact name, from CRM) on every note read (RW2-2). Without it a view names neither.
func WithNames(orders NumberReader, leads ContactReader) Option {
	return func(n *noteNames) { n.orders, n.leads = orders, leads }
}

// WithStall wires the clock and the one stall rule (messaging.SagaStalled) that decide whether a dispatching
// note is stalled: derived on every read with the injected now, never stored (design X4E §6). It panics on a
// nil clock or rule, as the command handlers do: a missing rule would leave every note silently unstalled.
func WithStall(now func() time.Time, stalled consignmentnote.StallRule) Option {
	if now == nil || stalled == nil {
		panic("query: WithStall now and stalled required")
	}
	return func(n *noteNames) { n.now, n.stalled = now, stalled }
}

// noteNames fills OrderNumberDisplay and CustomerName on a slice of views with ONE batched read of
// each source for the whole slice, never one per row. The rows were admitted by the caller's scope
// first, so no name leaks.
type noteNames struct {
	orders  NumberReader
	leads   ContactReader
	now     func() time.Time
	stalled consignmentnote.StallRule
}

func newNoteNames(opts []Option) noteNames {
	var n noteNames
	for _, o := range opts {
		o(&n)
	}
	return n
}

func (n noteNames) fill(ctx context.Context, tid tenant.ID, rows []ConsignmentNoteView) error {
	if len(rows) == 0 {
		return nil
	}
	if n.now != nil && n.stalled != nil {
		now := n.now()
		for i := range rows {
			rows[i].Stalled = consignmentnote.IsStalled(consignmentnote.Status(rows[i].Status), rows[i].DispatchRequestedAt, now, n.stalled)
		}
	}
	orderIDs, leadIDs := make([]string, 0, len(rows)), make([]string, 0, len(rows))
	for i := range rows {
		orderIDs = append(orderIDs, rows[i].OrderID)
		if rows[i].CustomerLeadID != "" {
			leadIDs = append(leadIDs, rows[i].CustomerLeadID)
		}
	}
	if n.orders != nil {
		numbers, err := n.orders.NumberDisplays(ctx, tenancy.ID(tid), distinct(orderIDs))
		if err != nil {
			return fmt.Errorf("order numbers: %w", err)
		}
		for i := range rows {
			rows[i].OrderNumberDisplay = numbers[rows[i].OrderID]
		}
	}
	if n.leads != nil && len(leadIDs) > 0 {
		contacts, err := n.leads.Contacts(ctx, tenancy.ID(tid), distinct(leadIDs))
		if err != nil {
			return fmt.Errorf("customer names: %w", err)
		}
		for i := range rows {
			rows[i].CustomerName = contacts[rows[i].CustomerLeadID].Name
		}
	}
	return nil
}

func distinct(ids []string) []string {
	out := slices.Clone(ids)
	slices.Sort(out)
	return slices.Compact(out)
}
