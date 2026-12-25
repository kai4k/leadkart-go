package command

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/domain/leaveaccount"
	"github.com/leadkart/leadkart-go/internal/people/domain/leavetype"
)

// LeaveAccountLister reads a year's accounts by member.
type LeaveAccountLister interface {
	Accounts(ctx context.Context, tenantID tenancy.ID, members []string, year int) (map[string]*leaveaccount.Account, error)
}

// GrantLeaveCommand brings members' accounts of the current leave year up to date.
type GrantLeaveCommand struct {
	TenantID tenancy.ID
	// Members is each member and when they were added to the company.
	Members map[string]time.Time
}

// GrantLeaveHandler books yearly grants and carry forwards.
type GrantLeaveHandler struct {
	d    Leave
	read LeaveAccountLister
	tx   pg.TenantUnitOfWork
}

// NewGrantLeaveHandler wires the handler.
func NewGrantLeaveHandler(d Leave, read LeaveAccountLister, tx pg.TenantUnitOfWork) GrantLeaveHandler {
	if read == nil || tx == nil {
		panic("command: NewGrantLeaveHandler accounts and tx required")
	}
	return GrantLeaveHandler{d: d.check(), read: read, tx: tx}
}

type credit struct {
	typeID   leavetype.ID
	kind     leaveaccount.Kind
	halfDays int
}

// Handle is safe to run again: a type is credited once per kind, member and year.
func (h GrantLeaveHandler) Handle(ctx context.Context, cmd GrantLeaveCommand) error {
	types, err := h.d.Types.ListAll(ctx, cmd.TenantID, true)
	if err != nil {
		return fmt.Errorf("grant leave: types: %w", err)
	}
	types = slices.DeleteFunc(types, func(t *leavetype.Type) bool { return t.Snapshot().Unlimited })
	if len(types) == 0 || len(cmd.Members) == 0 {
		return nil
	}
	policy, err := h.d.Policies.GetByID(ctx, cmd.TenantID)
	if err != nil {
		return fmt.Errorf("grant leave: policy: %w", err)
	}
	year := policy.Settings().LeaveYear(expiry.BusinessDay(h.d.Now(), h.d.Offset))
	start := policy.Settings().LeaveYearStart(year)
	members := make([]string, 0, len(cmd.Members))
	for m := range cmd.Members {
		members = append(members, m)
	}
	slices.Sort(members)
	current, err := h.read.Accounts(ctx, cmd.TenantID, members, year)
	if err != nil {
		return fmt.Errorf("grant leave: accounts: %w", err)
	}
	previous, err := h.read.Accounts(ctx, cmd.TenantID, members, year-1)
	if err != nil {
		return fmt.Errorf("grant leave: last year: %w", err)
	}
	for _, m := range members {
		registered := expiry.BusinessDay(cmd.Members[m], h.d.Offset)
		var due []credit
		var carry []*leavetype.Type
		for _, t := range types {
			s := t.Snapshot()
			due = append(due, credit{s.ID, leaveaccount.Grant, leaveaccount.ProRataHalfDays(s.YearlyQuotaHalfDays, start, registered)})
			if p := previous[m]; p != nil && carriable(p, s) > 0 &&
				(current[m] == nil || current[m].Balance(s.ID).CarriedHalfDays == 0) {
				carry = append(carry, t)
			}
		}
		if err := h.settle(ctx, cmd.TenantID, m, year, current[m], due, carry); err != nil {
			return fmt.Errorf("grant leave: member %s: %w", m, err)
		}
	}
	return nil
}

// carriable is what may still leave the year: days held by pending requests stay.
func carriable(p *leaveaccount.Account, s leavetype.Snapshot) int {
	b := p.Balance(s.ID)
	return min(b.AvailableHalfDays-b.PendingHalfDays, s.CarryForwardMaxHalfDays)
}

// settle books the member's year. A carry forward is taken off last year in the same transaction, so
// the days cannot be spent in both; last year is locked before this one.
//
// shortcut: each type carries once, days freed on last year afterwards stay there; top up when
// companies ask.
func (h GrantLeaveHandler) settle(ctx context.Context, tenantID tenancy.ID, member string, year int,
	seen *leaveaccount.Account, due []credit, carry []*leavetype.Type,
) error {
	if len(carry) == 0 {
		return h.book(ctx, tenantID, member, year, seen, due)
	}
	return h.tx.WithinTenantTx(ctx, tenantID, func(ctx context.Context) error {
		var all []credit
		err := h.d.Accounts.UpdateByKeys(ctx, tenantID, member, year-1, leaveaccount.ID(h.d.NewID()),
			func(p *leaveaccount.Account) (bool, error) {
				all = slices.Clone(due)
				booked := false
				for _, t := range carry {
					s := t.Snapshot()
					n := carriable(p, s)
					if p.Credit(leaveaccount.EntryID(h.d.NewID()), s.ID, leaveaccount.CarryOut, n, h.d.Now()) {
						all = append(all, credit{s.ID, leaveaccount.CarryForward, n})
						booked = true
					}
				}
				return booked, nil
			})
		if err != nil {
			return fmt.Errorf("carry out: %w", err)
		}
		return h.book(ctx, tenantID, member, year, seen, all)
	})
}

// book writes only when something is still owed, so the daily run locks no settled account.
func (h GrantLeaveHandler) book(ctx context.Context, tenantID tenancy.ID, member string, year int,
	seen *leaveaccount.Account, due []credit,
) error {
	apply := func(a *leaveaccount.Account) (bool, error) {
		booked := false
		for _, c := range due {
			booked = a.Credit(leaveaccount.EntryID(h.d.NewID()), c.typeID, c.kind, c.halfDays, h.d.Now()) || booked
		}
		return booked, nil
	}
	if seen != nil {
		// Credit is tried on a copy first.
		if owed, err := apply(leaveaccount.UnmarshalFromDB(seen.Snapshot())); err != nil || !owed {
			return err
		}
	} else if !slices.ContainsFunc(due, func(c credit) bool { return c.halfDays > 0 }) {
		return nil
	}
	return h.d.Accounts.UpdateByKeys(ctx, tenantID, member, year, leaveaccount.ID(h.d.NewID()), apply)
}
