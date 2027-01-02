package query

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// The document kinds of the sales register. [RegisterCreditNote] as a filter includes cancellation notes.
const (
	RegisterInvoice          = "invoice"
	RegisterCreditNote       = "credit_note"
	RegisterCancellationNote = "cancellation_note"
)

// ErrSellerOutOfReach is a seller_id the caller's orders scope does not cover.
var ErrSellerOutOfReach = errors.New("orders: seller is outside the caller's scope")

// SalesRegisterRow is one issued document. A note's money is negative.
type SalesRegisterRow struct {
	Kind                                 string
	ID, OrderID, Number                  string
	IssuedAt, Day                        time.Time // Day is the company's business day
	CustomerLeadID, CustomerName, GSTIN  string
	PlaceOfSupply                        string
	SellerID, SellerName                 string
	TaxablePaise, CGSTPaise, SGSTPaise   int64
	IGSTPaise, RoundOffPaise, TotalPaise int64
}

// SalesRegisterQuery asks for the register of a period, cut to the caller's lead scope.
type SalesRegisterQuery struct {
	TenantID                                  tenancy.ID
	Period                                    ReportPeriod
	Scope                                     leadscope.Scope
	CustomerID, SellerID, Kind, PlaceOfSupply string // "" = any
	Registered                                *bool  // nil = any
	After                                     RegisterAfter
	Limit                                     int // rows Handle reads
}

// SalesRegisterFilter is what each source statement binds.
type SalesRegisterFilter struct {
	Start, End                          time.Time
	RestrictLeads                       bool
	LeadIDs                             []string
	CustomerID, SellerID, PlaceOfSupply string
	Registered                          *bool
}

// RegisterAfter resumes the register after a row; the zero value starts it.
type RegisterAfter struct {
	At time.Time
	ID uuid.UUID
}

// SalesRegisterReader reads each source in (issued_at, id) order, after a position.
type SalesRegisterReader interface {
	SalesRegisterInvoices(ctx context.Context, tid tenancy.ID, f SalesRegisterFilter, after RegisterAfter, limit int) ([]SalesRegisterRow, error)
	SalesRegisterNotes(ctx context.Context, tid tenancy.ID, f SalesRegisterFilter, after RegisterAfter, limit int) ([]SalesRegisterRow, error)
	// CountSalesRegister counts each wanted source up to limit and adds them.
	CountSalesRegister(ctx context.Context, tid tenancy.ID, f SalesRegisterFilter, invoices, notes bool, limit int) (int, error)
}

// SalesRegisterHandler serves the sales register and its file.
type SalesRegisterHandler struct {
	reader SalesRegisterReader
	leads  LeadSource
	names  MemberNameReader
}

// NewSalesRegisterHandler wires the handler.
func NewSalesRegisterHandler(reader SalesRegisterReader, leads LeadSource, names MemberNameReader) SalesRegisterHandler {
	if reader == nil || leads == nil || names == nil {
		panic("query: NewSalesRegisterHandler dependencies required")
	}
	return SalesRegisterHandler{reader: reader, leads: leads, names: names}
}

// Handle reads the first q.Limit rows after q.After, invoices and notes merged by issue time.
func (h SalesRegisterHandler) Handle(ctx context.Context, q SalesRegisterQuery) (pagination.Page[SalesRegisterRow], error) {
	f, empty, err := h.filter(ctx, q)
	if err != nil || empty {
		return pagination.Page[SalesRegisterRow]{}, err
	}
	after, limit := q.After, q.Limit
	var rows []SalesRegisterRow
	if after.At.IsZero() {
		after.At = f.Start
	}
	if q.Kind != RegisterCreditNote {
		if rows, err = h.reader.SalesRegisterInvoices(ctx, q.TenantID, f, after, limit+1); err != nil {
			return pagination.Page[SalesRegisterRow]{}, fmt.Errorf("sales register: invoices: %w", err)
		}
	}
	if q.Kind != RegisterInvoice {
		notes, err := h.reader.SalesRegisterNotes(ctx, q.TenantID, f, after, limit+1)
		if err != nil {
			return pagination.Page[SalesRegisterRow]{}, fmt.Errorf("sales register: notes: %w", err)
		}
		rows = append(rows, notes...)
	}
	slices.SortStableFunc(rows, compareRegisterRows)
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	return pagination.Page[SalesRegisterRow]{Items: rows, HasMore: more}, h.complete(ctx, q, rows)
}

// Count is the register's row count, read no further than limit per source.
func (h SalesRegisterHandler) Count(ctx context.Context, q SalesRegisterQuery, limit int) (int, error) {
	f, empty, err := h.filter(ctx, q)
	if err != nil || empty {
		return 0, err
	}
	n, err := h.reader.CountSalesRegister(ctx, q.TenantID, f, q.Kind != RegisterCreditNote, q.Kind != RegisterInvoice, limit)
	if err != nil {
		return 0, fmt.Errorf("sales register: count: %w", err)
	}
	return n, nil
}

// filter applies the scope; empty says the scope sees nothing, so no source is read.
func (h SalesRegisterHandler) filter(ctx context.Context, q SalesRegisterQuery) (SalesRegisterFilter, bool, error) {
	if members, restricted := q.Scope.LeadFilter(); restricted && q.SellerID != "" && !slices.Contains(members, q.SellerID) {
		return SalesRegisterFilter{}, false, ErrSellerOutOfReach
	}
	ids, restricted, err := leadIDsInScope(ctx, q.Scope, h.leads, q.TenantID)
	if err != nil {
		return SalesRegisterFilter{}, false, fmt.Errorf("sales register: %w", err)
	}
	return SalesRegisterFilter{
		Start: q.Period.Start, End: q.Period.End, RestrictLeads: restricted, LeadIDs: ids,
		CustomerID: q.CustomerID, SellerID: q.SellerID, PlaceOfSupply: q.PlaceOfSupply, Registered: q.Registered,
	}, restricted && len(ids) == 0, nil
}

// complete sets each row's business day and seller name.
func (h SalesRegisterHandler) complete(ctx context.Context, q SalesRegisterQuery, rows []SalesRegisterRow) error {
	if len(rows) == 0 {
		return nil
	}
	sellers := make([]string, len(rows))
	for i := range rows {
		sellers[i] = rows[i].SellerID
	}
	// a note against an opening bill has no seller
	sellers = slices.DeleteFunc(sellers, func(id string) bool { return id == "" })
	slices.Sort(sellers)
	names, err := h.names.MemberNames(ctx, q.TenantID, slices.Compact(sellers))
	if err != nil {
		return fmt.Errorf("sales register: member names: %w", err)
	}
	for i := range rows {
		rows[i].Day = expiry.BusinessDay(rows[i].IssuedAt, q.Period.OffsetMinutes)
		rows[i].SellerName = names[rows[i].SellerID]
	}
	return nil
}

// compareRegisterRows is the statements' order: issue time, then id as Postgres compares a uuid.
func compareRegisterRows(a, b SalesRegisterRow) int {
	if c := a.IssuedAt.Compare(b.IssuedAt); c != 0 {
		return c
	}
	return strings.Compare(a.ID, b.ID) // canonical lowercase uuid text sorts as its bytes
}
