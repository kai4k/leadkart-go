package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
)

// RegisterNote is one consignment note as the register reads it.
type RegisterNote struct {
	ID, OrderID, CustomerLeadID, Status, Carrier, Docket string
	Boxes                                                int
	WeightGrams                                          int64
	CreatedAt                                            time.Time
	PackedAt, DispatchedAt, DeliveredAt, ExpectedAt      *time.Time
}

// RegisterFilter narrows the register: the notes created in [From, Before).
type RegisterFilter struct {
	From, Before, Now time.Time
	Carrier, Status   string
	LateOnly          bool
	Leads             LeadFilter
	Limit             int
}

// RegisterReader reads the register's notes, oldest first, at most Limit.
type RegisterReader interface {
	RegisterNotes(ctx context.Context, tenantID tenancy.ID, filter RegisterFilter) ([]RegisterNote, error)
}

// DispatchRegisterQuery asks for the register of a period. Its days are the company's business days.
type DispatchRegisterQuery struct {
	TenantID        tenancy.ID
	Period          reportperiod.Period
	Carrier, Status string
	LateOnly        bool
	// Scope is the caller's ORDERS lead scope; the zero Scope sees nothing.
	Scope leadscope.Scope
	Now   time.Time
	Limit int
}

// DispatchRegisterRow is one note with its days in the business calendar; the zero time is no day.
type DispatchRegisterRow struct {
	RegisterNote
	OrderNumber, Customer, City                      string
	Created, Packed, Dispatched, Delivered, Expected time.Time
	// DaysInTransit is nil for a note that never left, or whose journey failed.
	DaysInTransit *int
	Late          bool
}

// DispatchRegisterHandler answers the dispatch register.
type DispatchRegisterHandler struct {
	notes    RegisterReader
	leads    LeadSource
	numbers  NumberReader
	contacts ContactReader
	business BusinessDayReader
}

// NewDispatchRegisterHandler wires the handler.
func NewDispatchRegisterHandler(notes RegisterReader, leads LeadSource, numbers NumberReader, contacts ContactReader, business BusinessDayReader) DispatchRegisterHandler {
	if notes == nil || leads == nil || numbers == nil || contacts == nil || business == nil {
		panic("query: NewDispatchRegisterHandler notes, leads, numbers, contacts and business required")
	}
	return DispatchRegisterHandler{notes: notes, leads: leads, numbers: numbers, contacts: contacts, business: business}
}

// Handle lists the notes created in the period that the caller's orders scope sees.
func (h DispatchRegisterHandler) Handle(ctx context.Context, q DispatchRegisterQuery) ([]DispatchRegisterRow, error) {
	if q.TenantID == "" {
		return nil, errors.New("dispatch register: tenant id required")
	}
	var leads LeadFilter
	if members, _, restricted := q.Scope.Narrow(nil, false); restricted {
		leads.Restricted = true
		if len(members) > 0 {
			ids, err := h.leads.LeadIDsAssignedTo(ctx, q.TenantID, members)
			if err != nil {
				return nil, fmt.Errorf("dispatch register: leads: %w", err)
			}
			leads.IDs = ids
		}
		if leads.SeesNothing() {
			return nil, nil
		}
	}
	offset, err := h.business.OffsetMinutes(ctx, q.TenantID)
	if err != nil {
		return nil, fmt.Errorf("dispatch register: business day: %w", err)
	}
	from, before := q.Period.Instants(offset)
	// shortcut: the row cap counts the late_only superset; only a period of over 5,000 notes feels it.
	notes, err := h.notes.RegisterNotes(ctx, q.TenantID, RegisterFilter{
		From: from, Before: before, Now: q.Now, Carrier: q.Carrier, Status: q.Status, LateOnly: q.LateOnly, Leads: leads, Limit: q.Limit,
	})
	if err != nil {
		return nil, fmt.Errorf("dispatch register: %w", err)
	}
	rows := make([]DispatchRegisterRow, 0, len(notes))
	for _, n := range notes {
		if row := registerRow(n, q.Now, offset); row.Late || !q.LateOnly {
			rows = append(rows, row)
		}
	}
	return rows, h.name(ctx, q.TenantID, rows)
}

// registerRow places a note in the business calendar. A note is late when it arrived after its expected
// day, or has not arrived and that day has passed; a withdrawn note never is.
func registerRow(n RegisterNote, now time.Time, offset int) DispatchRegisterRow {
	day := func(t *time.Time) time.Time {
		if t == nil {
			return time.Time{}
		}
		return expiry.BusinessDay(*t, offset)
	}
	row := DispatchRegisterRow{
		RegisterNote: n, Created: day(&n.CreatedAt), Packed: day(n.PackedAt), Dispatched: day(n.DispatchedAt),
		Delivered: day(n.DeliveredAt), Expected: day(n.ExpectedAt),
	}
	arrived := row.Delivered
	if arrived.IsZero() {
		arrived = expiry.BusinessDay(now, offset)
	}
	status := consignmentnote.Status(n.Status)
	onTheWay := status == consignmentnote.StatusDispatched || status == consignmentnote.StatusInTransit
	if !row.Dispatched.IsZero() && (!row.Delivered.IsZero() || onTheWay) {
		days := int(arrived.Sub(row.Dispatched).Hours() / 24)
		row.DaysInTransit = &days
	}
	row.Late = status != consignmentnote.StatusWithdrawn && !row.Expected.IsZero() && arrived.After(row.Expected)
	return row
}

// name fills the order numbers and customers, one read of each for the whole report.
func (h DispatchRegisterHandler) name(ctx context.Context, tid tenancy.ID, rows []DispatchRegisterRow) error {
	if len(rows) == 0 {
		return nil
	}
	orderIDs, leadIDs := make([]string, 0, len(rows)), make([]string, 0, len(rows))
	for i := range rows {
		orderIDs, leadIDs = append(orderIDs, rows[i].OrderID), append(leadIDs, rows[i].CustomerLeadID)
	}
	numbers, err := h.numbers.NumberDisplays(ctx, tid, distinct(orderIDs))
	if err != nil {
		return fmt.Errorf("dispatch register: order numbers: %w", err)
	}
	contacts, err := h.contacts.Contacts(ctx, tid, distinct(leadIDs))
	if err != nil {
		return fmt.Errorf("dispatch register: customers: %w", err)
	}
	for i := range rows {
		rows[i].OrderNumber = numbers[rows[i].OrderID]
		c := contacts[rows[i].CustomerLeadID]
		rows[i].Customer, rows[i].City = c.Name, c.City
	}
	return nil
}
