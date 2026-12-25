package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/domain/leaveaccount"
	"github.com/leadkart/leadkart-go/internal/people/domain/leavetype"
)

// The keys a list of leave requests sorts by.
const (
	LeaveSortFrom    = "from"
	LeaveSortApplied = "applied"
)

// LeaveRow is one request and whose it is.
type LeaveRow struct {
	Member  string
	Request leaveaccount.Request
}

// OverlapFilter picks requests in States that touch From..To; a nil Members means everyone's.
type OverlapFilter struct {
	TenantID tenancy.ID
	From, To time.Time
	States   []leaveaccount.State
	Members  []string
}

// ListLeaveRequestsQuery is one page of requests; a nil Members means everyone's, zero From and To
// (bounds on the from date) mean every date.
type ListLeaveRequestsQuery struct {
	TenantID  tenancy.ID
	Members   []string
	State     leaveaccount.State
	TypeID    leavetype.ID
	From, To  time.Time
	ByApplied bool // by when applied rather than by from date
	Ascending bool
	PageSize  int
	Cursor    pagination.Cursor
}

// LeaveAccountReader reads a year's accounts by member; a nil members means everyone's.
type LeaveAccountReader interface {
	Accounts(ctx context.Context, tenantID tenancy.ID, members []string, year int) (map[string]*leaveaccount.Account, error)
}

// LeaveReadModel reads leave.
type LeaveReadModel interface {
	LeaveAccountReader
	GetRequest(ctx context.Context, tenantID tenancy.ID, id leaveaccount.RequestID) (LeaveRow, error)
	Overlapping(ctx context.Context, f OverlapFilter) ([]LeaveRow, error)
	ListRequests(ctx context.Context, q ListLeaveRequestsQuery) (pagination.Page[LeaveRow], error)
}

// LeaveTypeLoader lists the company's leave types.
type LeaveTypeLoader interface {
	ListAll(ctx context.Context, tenantID tenancy.ID, activeOnly bool) ([]*leavetype.Type, error)
}

// LeaveTypeView is one leave type as read.
type LeaveTypeView leavetype.Snapshot

// ListLeaveTypesHandler reads the company's leave types.
type ListLeaveTypesHandler struct{ types LeaveTypeLoader }

// NewListLeaveTypesHandler wires the handler.
func NewListLeaveTypesHandler(types LeaveTypeLoader) ListLeaveTypesHandler {
	if types == nil {
		panic("query: NewListLeaveTypesHandler types required")
	}
	return ListLeaveTypesHandler{types: types}
}

// ListLeaveTypesQuery asks for them.
type ListLeaveTypesQuery struct {
	TenantID   tenancy.ID
	ActiveOnly bool
}

// Handle answers them.
func (h ListLeaveTypesHandler) Handle(ctx context.Context, q ListLeaveTypesQuery) ([]LeaveTypeView, error) {
	types, err := h.types.ListAll(ctx, q.TenantID, q.ActiveOnly)
	if err != nil {
		return nil, fmt.Errorf("list leave types: %w", err)
	}
	out := make([]LeaveTypeView, 0, len(types))
	for _, t := range types {
		out = append(out, LeaveTypeView(t.Snapshot()))
	}
	return out, nil
}

// LeaveRequestsHandler reads requests.
type LeaveRequestsHandler struct{ read LeaveReadModel }

// NewLeaveRequestsHandler wires the handler.
func NewLeaveRequestsHandler(read LeaveReadModel) LeaveRequestsHandler {
	if read == nil {
		panic("query: NewLeaveRequestsHandler read model required")
	}
	return LeaveRequestsHandler{read: read}
}

// Handle answers a page.
func (h LeaveRequestsHandler) Handle(ctx context.Context, q ListLeaveRequestsQuery) (pagination.Page[LeaveRow], error) {
	page, err := h.read.ListRequests(ctx, q)
	if err != nil {
		return page, fmt.Errorf("list leave requests: %w", err)
	}
	return page, nil
}

// GetLeaveRequestQuery names one request.
type GetLeaveRequestQuery struct {
	TenantID tenancy.ID
	ID       leaveaccount.RequestID
}

// GetLeaveRequestHandler reads one request.
type GetLeaveRequestHandler struct{ read LeaveReadModel }

// NewGetLeaveRequestHandler wires the handler.
func NewGetLeaveRequestHandler(read LeaveReadModel) GetLeaveRequestHandler {
	if read == nil {
		panic("query: NewGetLeaveRequestHandler read model required")
	}
	return GetLeaveRequestHandler{read: read}
}

// Handle answers it.
func (h GetLeaveRequestHandler) Handle(ctx context.Context, q GetLeaveRequestQuery) (LeaveRow, error) {
	row, err := h.read.GetRequest(ctx, q.TenantID, q.ID)
	if err != nil {
		return LeaveRow{}, fmt.Errorf("get leave request: %w", err)
	}
	return row, nil
}

// OverlappingLeaveHandler reads who else is off in a span.
type OverlappingLeaveHandler struct{ read LeaveReadModel }

// NewOverlappingLeaveHandler wires the handler.
func NewOverlappingLeaveHandler(read LeaveReadModel) OverlappingLeaveHandler {
	if read == nil {
		panic("query: NewOverlappingLeaveHandler read model required")
	}
	return OverlappingLeaveHandler{read: read}
}

// Handle answers the requests.
func (h OverlappingLeaveHandler) Handle(ctx context.Context, f OverlapFilter) ([]LeaveRow, error) {
	rows, err := h.read.Overlapping(ctx, f)
	if err != nil {
		return nil, fmt.Errorf("overlapping leave: %w", err)
	}
	return rows, nil
}

// LeaveBalancesQuery asks for members' balances of one leave year.
type LeaveBalancesQuery struct {
	TenantID tenancy.ID
	Members  []string
	Year     int
}

// LeaveBalancesView is every type and each member's standing in it, in type order. An inactive type
// is listed for a member only when the year moved it.
type LeaveBalancesView struct {
	Types    []LeaveTypeView
	Balances map[string][]leaveaccount.Balance
}

// LeaveBalancesHandler reads balances.
type LeaveBalancesHandler struct {
	types LeaveTypeLoader
	read  LeaveAccountReader
}

// NewLeaveBalancesHandler wires the handler.
func NewLeaveBalancesHandler(types LeaveTypeLoader, read LeaveAccountReader) LeaveBalancesHandler {
	if types == nil || read == nil {
		panic("query: NewLeaveBalancesHandler dependencies required")
	}
	return LeaveBalancesHandler{types: types, read: read}
}

// Handle answers them.
func (h LeaveBalancesHandler) Handle(ctx context.Context, q LeaveBalancesQuery) (LeaveBalancesView, error) {
	out := LeaveBalancesView{Balances: make(map[string][]leaveaccount.Balance, len(q.Members))}
	types, err := h.types.ListAll(ctx, q.TenantID, false)
	if err != nil {
		return out, fmt.Errorf("leave balances: types: %w", err)
	}
	for _, t := range types {
		out.Types = append(out.Types, LeaveTypeView(t.Snapshot()))
	}
	accounts, err := h.read.Accounts(ctx, q.TenantID, q.Members, q.Year)
	if err != nil {
		return out, fmt.Errorf("leave balances: accounts: %w", err)
	}
	for _, m := range q.Members {
		rows := []leaveaccount.Balance{}
		for _, t := range out.Types {
			b := leaveaccount.Balance{TypeID: t.ID}
			if a := accounts[m]; a != nil {
				b = a.Balance(t.ID)
			}
			if t.Active || b != (leaveaccount.Balance{TypeID: t.ID}) {
				rows = append(rows, b)
			}
		}
		out.Balances[m] = rows
	}
	return out, nil
}
