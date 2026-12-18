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

// LeadFilter is the lead scope of a note read (ADR 0076 N-9: a note follows its order's lead, which the
// note keeps as customer_lead_id). Restricted false = the whole company; otherwise only the notes whose
// customer lead is one of IDs (possibly none). Built from [leadscope.Scope.LeadFilter] by notesLeadFilter
// for the C-3 list; the Home's dispatch widgets build the same filter in the adapter from the
// [homefacts.LeadRestriction] the Home resolved from the same scope, so both bind the same ids.
type LeadFilter struct {
	Restricted bool
	IDs        []string
}

// notesLeadFilter resolves the caller's ORDERS scope into the [LeadFilter] of a note read. A restricted
// filter with no id means the caller sees no note: the read can answer empty without running.
func notesLeadFilter(ctx context.Context, scope leadscope.Scope, leads LeadSource, tenantID tenant.ID) (LeadFilter, error) {
	members, restricted := scope.LeadFilter()
	if !restricted || len(members) == 0 {
		return LeadFilter{Restricted: restricted}, nil
	}
	ids, err := leads.LeadIDsAssignedTo(ctx, tenancy.ID(tenantID), members)
	if err != nil {
		return LeadFilter{}, fmt.Errorf("notes lead filter: %w", err)
	}
	return LeadFilter{Restricted: true, IDs: ids}, nil
}

// SeesNothing reports a restricted filter that holds no lead.
func (f LeadFilter) SeesNothing() bool { return f.Restricted && len(f.IDs) == 0 }

// NoteListFilter narrows the consignment-note list. Every field is off at its zero value.
type NoteListFilter struct {
	// Status is an exact status ("" = every status). The port validates it.
	Status string
	// Leads limits the list to the caller's orders scope. The handler sets it; the port never does.
	Leads LeadFilter
}

// NoteReader is the read side of the note list, declared with its consumer; the implementation lives
// in dispatch/adapters. Rows come ordered (created_at DESC, id DESC) per ADR 0038, after the cursor, at
// most limit.
type NoteReader interface {
	ListNotes(ctx context.Context, tenantID tenant.ID, filter NoteListFilter, cursor pagination.Cursor, limit int) ([]ConsignmentNoteView, error)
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
	notes NoteReader
	leads LeadSource
	names noteNames
}

// NewListConsignmentNotesPageHandler wires the handler; [WithNames] names each row's order and customer.
func NewListConsignmentNotesPageHandler(notes NoteReader, leads LeadSource, opts ...Option) ListConsignmentNotesPageHandler {
	if notes == nil || leads == nil {
		panic("query: NewListConsignmentNotesPageHandler notes and leads required")
	}
	return ListConsignmentNotesPageHandler{notes: notes, leads: leads, names: newNoteNames(opts)}
}

// Handle asks the reader for one row more than the page holds. A whole-company scope (dispatch, accounts)
// reads with no lead filter; a restricted one is bound to the leads it sees (the same ids the orders
// lists bind), and a scope that sees no lead answers an empty page without reading.
func (h ListConsignmentNotesPageHandler) Handle(ctx context.Context, q ListConsignmentNotesPageQuery) (pagination.Page[ConsignmentNoteView], error) {
	if q.TenantID == "" {
		return pagination.Page[ConsignmentNoteView]{}, errors.New("dispatch list_consignment_notes: tenant id required")
	}
	leads, err := notesLeadFilter(ctx, q.Scope, h.leads, q.TenantID)
	if err != nil {
		return pagination.Page[ConsignmentNoteView]{}, fmt.Errorf("dispatch list_consignment_notes: %w", err)
	}
	if leads.SeesNothing() {
		return pagination.Page[ConsignmentNoteView]{Items: []ConsignmentNoteView{}}, nil
	}
	filter := NoteListFilter{Status: q.Status, Leads: leads}
	size := pagination.ClampPageSize(q.PageSize)
	rows, err := h.notes.ListNotes(ctx, q.TenantID, filter, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[ConsignmentNoteView]{}, fmt.Errorf("dispatch list_consignment_notes: %w", err)
	}
	page, err := pagination.BuildPage(rows, size, pagination.BindTenant(pagination.ListDispatchConsignmentNotes, q.TenantID), func(v ConsignmentNoteView) pagination.Cursor {
		return pagination.Cursor{SortValue: v.CreatedAt, ID: v.ID}
	})
	if err != nil {
		return pagination.Page[ConsignmentNoteView]{}, err
	}
	if page.Items == nil {
		page.Items = []ConsignmentNoteView{}
	}
	if err := h.names.fill(ctx, q.TenantID, page.Items); err != nil { // the page only, never the peek row
		return pagination.Page[ConsignmentNoteView]{}, fmt.Errorf("dispatch list_consignment_notes: %w", err)
	}
	return page, nil
}
