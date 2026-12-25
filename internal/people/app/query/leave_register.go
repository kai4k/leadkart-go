package query

import (
	"context"
	"fmt"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
	"github.com/leadkart/leadkart-go/internal/people/domain/leaveaccount"
	"github.com/leadkart/leadkart-go/internal/people/domain/leavetype"
)

// BalanceRegisterQuery is one leave year's balances of everyone the filters keep.
type BalanceRegisterQuery struct {
	TenantID tenancy.ID
	Year     int
	Filter   RegisterFilter
	TypeID   leavetype.ID // empty for every type
	Sort     RegisterSort // "name:asc" or "available:desc"
}

// BalanceRow is one member's balances.
type BalanceRow struct {
	Member   attendance.Member
	Balances []leaveaccount.Balance
}

// BalanceRegister is the types and a page of members.
type BalanceRegister struct {
	Types []LeaveTypeView
	Page  pagination.Page[BalanceRow]
}

// BalanceRegisterHandler reads the balance register.
type BalanceRegisterHandler struct {
	balances LeaveBalancesHandler
	staff    attendance.Directory
}

// NewBalanceRegisterHandler wires the handler.
func NewBalanceRegisterHandler(balances LeaveBalancesHandler, staff attendance.Directory) BalanceRegisterHandler {
	if staff == nil {
		panic("query: NewBalanceRegisterHandler directory required")
	}
	return BalanceRegisterHandler{balances: balances, staff: staff}
}

// Handle answers the page; [ErrTooManyMembers] past [MaxRegisterMembers].
func (h BalanceRegisterHandler) Handle(ctx context.Context, q BalanceRegisterQuery) (BalanceRegister, error) {
	all, err := h.staff.Members(ctx, q.TenantID)
	if err != nil {
		return BalanceRegister{}, fmt.Errorf("balance register: members: %w", err)
	}
	var members []attendance.Member
	var ids []string
	for _, m := range all {
		if m.LeftAt.IsZero() && q.Filter.keeps(m) {
			members, ids = append(members, m), append(ids, m.ID)
		}
	}
	if len(members) > MaxRegisterMembers {
		return BalanceRegister{}, ErrTooManyMembers
	}
	view, err := h.balances.Handle(ctx, LeaveBalancesQuery{TenantID: q.TenantID, Members: ids, Year: q.Year})
	if err != nil {
		return BalanceRegister{}, fmt.Errorf("balance register: %w", err)
	}
	rows := make([]BalanceRow, 0, len(members))
	for _, m := range members {
		row := BalanceRow{Member: m, Balances: []leaveaccount.Balance{}}
		for _, b := range view.Balances[m.ID] {
			if q.TypeID == "" || b.TypeID == q.TypeID {
				row.Balances = append(row.Balances, b)
			}
		}
		rows = append(rows, row)
	}
	byName := strings.HasPrefix(q.Sort.Key, "name:")
	page, err := pageInMemory(rows, q.Sort, pagination.BindTenant(pagination.ListPeopleLeaveBalances, q.TenantID),
		func(r BalanceRow) (int64, string, string) {
			if byName {
				return 0, strings.ToLower(r.Member.Name), r.Member.ID
			}
			var available int64
			for _, b := range r.Balances {
				available += int64(b.AvailableHalfDays)
			}
			return available, "", r.Member.ID
		})
	if err != nil {
		return BalanceRegister{}, fmt.Errorf("balance register: page: %w", err)
	}
	return BalanceRegister{Types: view.Types, Page: page}, nil
}
