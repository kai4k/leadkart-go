package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// NoteListFilter narrows the consignment-note list. Every field is off at its zero value.
type NoteListFilter struct {
	// Status is an exact status ("" = every status). The port validates it.
	Status string
	// RestrictToOrders limits the list to the notes of OrderIDs (possibly none). The handler sets it
	// from the caller's orders scope (ADR 0076 N-9); the port never does.
	RestrictToOrders bool
	OrderIDs         []string
}

// NoteReader is the read side of the note list, declared with its consumer; the implementation lives
// in dispatch/adapters. Rows come ordered (created_at DESC, id DESC) per ADR 0038, after the cursor, at
// most limit.
type NoteReader interface {
	ListNotes(ctx context.Context, tenantID tenant.ID, filter NoteListFilter, cursor pagination.Cursor, limit int) ([]ConsignmentNoteView, error)
}

// OrderLister answers which orders belong to a set of leads. The orders are Orders' data, so the
// composition root binds this (a note follows the lead scope of its order, ADR 0076 N-9).
type OrderLister interface {
	OrderIDsOfLeads(ctx context.Context, tenantID tenancy.ID, leadIDs []string) ([]string, error)
}

// ListConsignmentNotesPageQuery is the cursor-paginated note list under tenant scope.
type ListConsignmentNotesPageQuery struct {
	TenantID tenant.ID
	Cursor   pagination.Cursor
	PageSize int
	Status   string
	// Scope is the caller's ORDERS lead scope; the zero Scope sees nothing.
	Scope leadscope.Scope
}

// ListConsignmentNotesPageHandler returns a keyset-paginated page of notes (C-3).
type ListConsignmentNotesPageHandler struct {
	notes  NoteReader
	leads  leadscope.LeadSource
	orders OrderLister
}

// NewListConsignmentNotesPageHandler wires the handler.
func NewListConsignmentNotesPageHandler(notes NoteReader, leads leadscope.LeadSource, orders OrderLister) ListConsignmentNotesPageHandler {
	if notes == nil || leads == nil || orders == nil {
		panic("query: NewListConsignmentNotesPageHandler notes, leads and orders required")
	}
	return ListConsignmentNotesPageHandler{notes: notes, leads: leads, orders: orders}
}

// Handle asks the reader for one row more than the page holds. A whole-company scope (dispatch, accounts)
// reads with no order filter; a restricted one is bound to the orders of the leads it sees, and a scope
// that sees no order answers an empty page without reading.
func (h ListConsignmentNotesPageHandler) Handle(ctx context.Context, q ListConsignmentNotesPageQuery) (pagination.Page[ConsignmentNoteView], error) {
	if q.TenantID == "" {
		return pagination.Page[ConsignmentNoteView]{}, errors.New("dispatch list_consignment_notes: tenant id required")
	}
	filter := NoteListFilter{Status: q.Status}
	leadIDs, restricted, err := q.Scope.LeadFilter(ctx, h.leads, tenancy.ID(q.TenantID))
	if err != nil {
		return pagination.Page[ConsignmentNoteView]{}, fmt.Errorf("dispatch list_consignment_notes: %w", err)
	}
	if restricted {
		orderIDs := []string{}
		if len(leadIDs) > 0 {
			if orderIDs, err = h.orders.OrderIDsOfLeads(ctx, tenancy.ID(q.TenantID), leadIDs); err != nil {
				return pagination.Page[ConsignmentNoteView]{}, fmt.Errorf("dispatch list_consignment_notes: %w", err)
			}
		}
		if len(orderIDs) == 0 {
			return pagination.Page[ConsignmentNoteView]{Items: []ConsignmentNoteView{}}, nil
		}
		filter.RestrictToOrders, filter.OrderIDs = true, orderIDs
	}
	size := pagination.ClampPageSize(q.PageSize)
	rows, err := h.notes.ListNotes(ctx, q.TenantID, filter, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[ConsignmentNoteView]{}, fmt.Errorf("dispatch list_consignment_notes: %w", err)
	}
	page := pagination.BuildPage(rows, size, func(v ConsignmentNoteView) pagination.Cursor {
		return pagination.Cursor{SortValue: v.CreatedAt, ID: v.ID}
	})
	if page.Items == nil {
		page.Items = []ConsignmentNoteView{}
	}
	return page, nil
}
