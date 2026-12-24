package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// ErrCustomerSearchTooBroad is returned when a customer-name search matches more leads than the list
// can bind ([MaxCustomerMatches]): the caller must type more of the name, never get a cut list.
var ErrCustomerSearchTooBroad = errors.New("dispatch query: customer search matches too many leads")

// ErrDocketSearchTooBroad is returned when a docket search matches more notes than [MaxDocketMatches]: the
// caller must type more of the number, never get a cut list.
var ErrDocketSearchTooBroad = errors.New("dispatch query: docket search matches too many notes")

// MaxDocketMatches caps the notes a docket search reads.
const MaxDocketMatches = 2000

// MaxCustomerMatches caps the leads a name search may bind into the list (the orders lists' cap).
const MaxCustomerMatches = 2000

// LeadFilter is the lead scope of a note read (ADR 0076 N-9: a note follows its order's lead, which the
// note keeps as customer_lead_id). Restricted false = the whole company; otherwise only the notes whose
// customer lead is one of IDs (possibly none). The list builds it from the caller's scope, the owner,
// team and customer filters; the Home's dispatch widgets build the same filter in the adapter from the
// [homefacts.LeadRestriction] the Home resolved from the same scope, so both bind the same ids.
type LeadFilter struct {
	Restricted bool
	IDs        []string
}

// SeesNothing reports a restricted filter that holds no lead.
func (f LeadFilter) SeesNothing() bool { return f.Restricted && len(f.IDs) == 0 }

// NoteListFilter narrows the consignment-note list. Every field is off at its zero value; the values
// inside one field are alternatives, the fields all apply.
type NoteListFilter struct {
	Statuses []string
	Carriers []string
	// FailureReasons match the reason a delivery failed or the code a dispatch failed with.
	FailureReasons []string
	// The instants the asked days span in the company's business day, half open.
	CreatedFrom, CreatedBefore       *time.Time
	DispatchedFrom, DispatchedBefore *time.Time
	// Eway is "" (any), "recorded", or "missing": over the e-way threshold with no bill.
	Eway string
	// Docket is the start of a docket number, any case.
	Docket string
	// Leads limits the list to the caller's orders scope. The handler sets it; the port never does.
	Leads LeadFilter
}

// NoteKey is a note's place in a list's order: the value of the sort's column (nil when the note has none) and the id.
type NoteKey struct {
	ID string
	At *time.Time
}

// NoteKeyOf is a row's place in the sort's order.
func NoteKeyOf(v ConsignmentNoteView, sort listquery.Sort) NoteKey {
	switch sort.Key {
	case "dispatched":
		return NoteKey{ID: v.ID, At: v.DispatchedAt}
	case "expected_delivery":
		return NoteKey{ID: v.ID, At: v.ExpectedDeliveryAt}
	}
	return NoteKey{ID: v.ID, At: &v.CreatedAt}
}

// Cursor is the cursor that resumes the list after this key.
func (k NoteKey) Cursor(sort listquery.Sort) pagination.Cursor {
	c := pagination.Cursor{Key: sort.String(), ID: k.ID, Null: k.At == nil}
	if k.At != nil {
		c.SortValue = *k.At
	}
	return c
}

// NoteScan is one read of the list: the rows, and where to resume when the read stopped at its scan
// budget before the page filled (nil otherwise).
type NoteScan struct {
	Rows   []ConsignmentNoteView
	Resume *pagination.Cursor
}

// NoteReader is the read side of the note list, declared with its consumer; the implementation lives
// in dispatch/adapters. Rows come in the sort's order, after the cursor, at most limit.
type NoteReader interface {
	ListNotes(ctx context.Context, tenantID tenancy.ID, filter NoteListFilter, sort listquery.Sort, cursor pagination.Cursor, limit int) (NoteScan, error)
}

// CustomerSearch answers which leads' names start with a text (CRM's LeadDirectory answers it): the
// module holds only lead ids.
type CustomerSearch interface {
	SearchByName(ctx context.Context, tenantID tenancy.ID, query string, limit int) ([]string, error)
	SearchByNameAssignedTo(ctx context.Context, tenantID tenancy.ID, query string, assignees []string, limit int) ([]string, error)
}

// BusinessDayReader answers the company's civil-time offset from UTC in minutes (its commerce policy's
// business day), which turns an asked day into instants.
type BusinessDayReader interface {
	OffsetMinutes(ctx context.Context, tenantID tenancy.ID) (int, error)
}

// ListConsignmentNotesPageQuery is the cursor-paginated note list under tenant scope.
type ListConsignmentNotesPageQuery struct {
	TenantID tenancy.ID
	Sort     listquery.Sort
	Cursor   pagination.Cursor
	PageSize int

	Statuses, Carriers, FailureReasons []string
	Eway                               string
	Created, Dispatched                listquery.DateRange
	Owners                             listquery.OwnerQuery
	Docket, Customer                   string

	// Scope is the caller's ORDERS lead scope; the zero Scope sees nothing.
	Scope leadscope.Scope
}

// ListConsignmentNotesPageHandler returns a keyset-paginated page of notes (C-3).
type ListConsignmentNotesPageHandler struct {
	notes     NoteReader
	leads     LeadSource
	team      TeamReader
	customers CustomerSearch
	business  BusinessDayReader
	names     noteNames
}

// NewListConsignmentNotesPageHandler wires the handler; [WithNames] names each row's order and customer.
func NewListConsignmentNotesPageHandler(notes NoteReader, leads LeadSource, team TeamReader, customers CustomerSearch,
	business BusinessDayReader, opts ...Option,
) ListConsignmentNotesPageHandler {
	if notes == nil || leads == nil || team == nil || customers == nil || business == nil {
		panic("query: NewListConsignmentNotesPageHandler notes, leads, team, customers and business required")
	}
	return ListConsignmentNotesPageHandler{
		notes: notes, leads: leads, team: team, customers: customers, business: business, names: newNoteNames(opts),
	}
}

// Handle asks the reader for one row more than the page holds. A whole-company scope (dispatch, accounts)
// with no owner, team or customer asked reads with no lead filter; otherwise the list is bound to the
// leads those leave, and leads that leave none answer an empty page without reading.
func (h ListConsignmentNotesPageHandler) Handle(ctx context.Context, q ListConsignmentNotesPageQuery) (pagination.Page[ConsignmentNoteView], error) {
	var none pagination.Page[ConsignmentNoteView]
	if q.TenantID == "" {
		return none, errors.New("dispatch list_consignment_notes: tenant id required")
	}
	leads, err := h.leadFilter(ctx, q)
	if err != nil {
		return none, fmt.Errorf("dispatch list_consignment_notes: %w", err)
	}
	if leads.SeesNothing() {
		return pagination.Page[ConsignmentNoteView]{Items: []ConsignmentNoteView{}}, nil
	}
	filter := NoteListFilter{
		Statuses: q.Statuses, Carriers: q.Carriers, FailureReasons: q.FailureReasons, Eway: q.Eway, Docket: q.Docket, Leads: leads,
	}
	if err := h.days(ctx, q, &filter); err != nil {
		return none, fmt.Errorf("dispatch list_consignment_notes: %w", err)
	}
	size := pagination.ClampPageSize(q.PageSize)
	scan, err := h.notes.ListNotes(ctx, q.TenantID, filter, q.Sort, q.Cursor, size+1)
	if err != nil {
		return none, fmt.Errorf("dispatch list_consignment_notes: %w", err)
	}
	rows := scan.Rows
	if rows == nil {
		rows = []ConsignmentNoteView{}
	}
	bind := pagination.BindTenant(pagination.ListDispatchConsignmentNotes, q.TenantID)
	page, err := pagination.BuildWalkPage(rows, size, scan.Resume, bind, func(v ConsignmentNoteView) pagination.Cursor {
		return NoteKeyOf(v, q.Sort).Cursor(q.Sort)
	})
	if err != nil {
		return none, err
	}
	if err := h.names.fill(ctx, q.TenantID, page.Items); err != nil { // the page only, never the peek row
		return none, fmt.Errorf("dispatch list_consignment_notes: %w", err)
	}
	return page, nil
}

// leadFilter is the leads the list is bound to. The owner and team filters narrow the scope (an owner
// outside it is nobody); a customer search runs inside what they leave, so its cap counts only leads
// the caller may see.
func (h ListConsignmentNotesPageHandler) leadFilter(ctx context.Context, q ListConsignmentNotesPageQuery) (LeadFilter, error) {
	tid := tenancy.ID(q.TenantID)
	requested := append([]string(nil), q.Owners.Owners...)
	if q.Owners.Team != "" {
		nodes, err := h.team.Subtree(ctx, tid, q.Owners.Team)
		if err != nil {
			return LeadFilter{}, fmt.Errorf("team: %w", err)
		}
		for _, n := range nodes {
			requested = append(requested, n.ID)
		}
		if len(requested) == 0 {
			return LeadFilter{Restricted: true}, nil // a team of nobody asks for nobody, never the whole scope
		}
	}
	members, _, restricted := q.Scope.Narrow(requested, false)
	if restricted && len(members) == 0 {
		return LeadFilter{Restricted: true}, nil
	}
	var (
		ids []string
		err error
	)
	switch {
	case q.Customer != "" && restricted:
		ids, err = h.customers.SearchByNameAssignedTo(ctx, tid, q.Customer, members, MaxCustomerMatches+1)
	case q.Customer != "":
		ids, err = h.customers.SearchByName(ctx, tid, q.Customer, MaxCustomerMatches+1)
	case restricted:
		ids, err = h.leads.LeadIDsAssignedTo(ctx, tid, members)
	default:
		return LeadFilter{}, nil
	}
	if err != nil {
		return LeadFilter{}, fmt.Errorf("notes lead filter: %w", err)
	}
	if q.Customer != "" && len(ids) > MaxCustomerMatches {
		return LeadFilter{}, ErrCustomerSearchTooBroad
	}
	return LeadFilter{Restricted: true, IDs: ids}, nil
}

// days turns the asked days into the instants they span in the company's business day. No day asked
// reads no policy.
func (h ListConsignmentNotesPageHandler) days(ctx context.Context, q ListConsignmentNotesPageQuery, f *NoteListFilter) error {
	if q.Created == (listquery.DateRange{}) && q.Dispatched == (listquery.DateRange{}) {
		return nil
	}
	offset, err := h.business.OffsetMinutes(ctx, q.TenantID)
	if err != nil {
		return fmt.Errorf("business day: %w", err)
	}
	span := func(r listquery.DateRange) (from, before *time.Time) {
		if r.From != nil {
			at := expiry.DayStart(*r.From, offset)
			from = &at
		}
		if r.To != nil {
			at := expiry.DayStart(r.To.AddDate(0, 0, 1), offset) // the whole of that day
			before = &at
		}
		return from, before
	}
	f.CreatedFrom, f.CreatedBefore = span(q.Created)
	f.DispatchedFrom, f.DispatchedBefore = span(q.Dispatched)
	return nil
}
