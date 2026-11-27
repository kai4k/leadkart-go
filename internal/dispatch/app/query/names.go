package query

import (
	"context"
	"fmt"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/orderref"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Option configures a note read handler.
type Option func(*noteNames)

// WithNames wires what names a note's order (its human number, from Orders) and the order's customer
// (the lead's contact name, from CRM) on every note read (RW2-2). Without it a view names neither.
func WithNames(orders orderref.NumberReader, leads leadcontact.ContactReader) Option {
	return func(n *noteNames) { n.orders, n.leads = orders, leads }
}

// noteNames fills OrderNumberDisplay and CustomerName on a slice of views with ONE batched read of
// each source for the whole slice, never one per row. The rows were admitted by the caller's scope
// first, so no name leaks.
type noteNames struct {
	orders orderref.NumberReader
	leads  leadcontact.ContactReader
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
