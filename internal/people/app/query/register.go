package query

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
	"github.com/leadkart/leadkart-go/internal/people/domain/holiday"
	"github.com/leadkart/leadkart-go/internal/people/domain/leaveaccount"
	"github.com/leadkart/leadkart-go/internal/people/domain/leavetype"
	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"
)

// MaxRegisterMembers bounds a register.
// shortcut: rows are built and sorted in memory per request; a read model past this size.
const MaxRegisterMembers = 5000

// ErrTooManyMembers refuses a register wider than [MaxRegisterMembers].
var ErrTooManyMembers = errors.New("register: too many members, narrow the filters")

// RangeLister reads every member's stored days in a date range.
type RangeLister interface {
	ListBetween(ctx context.Context, tenantID tenancy.ID, from, to time.Time) ([]*attendance.Day, error)
}

// FirstSignInLister reads each member's first sign-in in [from, until).
type FirstSignInLister interface {
	ListFirstPerMember(ctx context.Context, tenantID tenancy.ID, from, until time.Time) (map[string]time.Time, error)
}

// RegisterFilter narrows the rows; a nil Members means everyone.
type RegisterFilter struct {
	Members     []string
	Department  string
	Designation string
	Search      string // part of the name
}

func (f RegisterFilter) keeps(m attendance.Member) bool {
	return (f.Members == nil || slices.Contains(f.Members, m.ID)) &&
		(f.Department == "" || strings.EqualFold(f.Department, m.Department)) &&
		(f.Designation == "" || strings.EqualFold(f.Designation, m.Designation)) &&
		(f.Search == "" || strings.Contains(strings.ToLower(m.Name), strings.ToLower(f.Search)))
}

// RegisterSort is how the rows are paged.
type RegisterSort struct {
	Key      string // "<key>:<dir>"
	Cursor   pagination.Cursor
	PageSize int
}

// DayRegisterQuery is one date's register.
type DayRegisterQuery struct {
	TenantID tenancy.ID
	Date     time.Time
	Filter   RegisterFilter
	Status   attendance.Status // empty for every status
	Sort     RegisterSort
}

// MonthRegisterQuery is one month's register; Month is its first day.
type MonthRegisterQuery struct {
	TenantID tenancy.ID
	Month    time.Time
	Filter   RegisterFilter
	Sort     RegisterSort
}

// DayRow is one member on one date.
type DayRow struct {
	Member        attendance.Member
	Status        attendance.Status
	Day           DayView // zero when not started
	FirstSignInAt time.Time
	LeaveTypeCode string // set on a leave day
}

// DayRegister is a page of rows and the counts by status of everyone the filters keep.
type DayRegister struct {
	Page     pagination.Page[DayRow]
	ByStatus map[attendance.Status]int
}

// MonthDay is one cell of the month.
type MonthDay struct {
	Date        time.Time
	Status      attendance.Status // empty for a working day still ahead
	LateMinutes int
	// LeaveTypeCode is set on a leave day.
	LeaveTypeCode string
}

// Totals counts statuses; Present includes late days.
type Totals struct {
	Present, Late, HalfDays, Absent int
	LeaveHalfDays                   int
	WorkedMinutes                   int
}

func (t *Totals) add(s attendance.Status, worked int) {
	switch s {
	case attendance.StatusPresent:
		t.Present++
	case attendance.StatusLate:
		t.Present++
		t.Late++
	case attendance.StatusHalfDay:
		t.HalfDays++
	case attendance.StatusAbsent:
		t.Absent++
	case attendance.StatusOnLeave:
		t.LeaveHalfDays += 2
	case attendance.StatusHalfDayLeave:
		t.LeaveHalfDays++
	}
	t.WorkedMinutes += worked
}

// MonthRow is one member's month.
type MonthRow struct {
	Member attendance.Member
	Days   []MonthDay
	Totals Totals
}

// MonthRegister is a page of rows, the totals of everyone the filters keep and the month's days off.
type MonthRegister struct {
	Page                 pagination.Page[MonthRow]
	Summary              Totals
	Holidays, WeeklyOffs int
}

// registerSource is what both registers are read from.
type registerSource struct {
	days     RangeLister
	policies PolicyLoader
	holidays HolidayLoader
	staff    attendance.Directory
	leaves   LeaveReadModel
	types    LeaveTypeLoader
	now      func() time.Time
	offset   int
}

func newRegisterSource(days RangeLister, policies PolicyLoader, holidays HolidayLoader, directory attendance.Directory,
	leaves LeaveReadModel, types LeaveTypeLoader, now func() time.Time, offsetMinutes int,
) registerSource {
	if days == nil || policies == nil || holidays == nil || directory == nil || leaves == nil || types == nil || now == nil {
		panic("query: register dependencies required")
	}
	return registerSource{days: days, policies: policies, holidays: holidays, staff: directory, leaves: leaves, types: types, now: now, offset: offsetMinutes}
}

// DayRegisterHandler reads one date's register.
type DayRegisterHandler struct {
	registerSource
	signIns FirstSignInLister
}

// NewDayRegisterHandler wires the handler.
func NewDayRegisterHandler(days RangeLister, policies PolicyLoader, holidays HolidayLoader, directory attendance.Directory,
	leaves LeaveReadModel, types LeaveTypeLoader, signIns FirstSignInLister, now func() time.Time, offsetMinutes int,
) DayRegisterHandler {
	if signIns == nil {
		panic("query: NewDayRegisterHandler sign-ins required")
	}
	return DayRegisterHandler{registerSource: newRegisterSource(days, policies, holidays, directory, leaves, types, now, offsetMinutes), signIns: signIns}
}

// MonthRegisterHandler reads one month's register.
type MonthRegisterHandler struct{ registerSource }

// NewMonthRegisterHandler wires the handler.
func NewMonthRegisterHandler(days RangeLister, policies PolicyLoader, holidays HolidayLoader, directory attendance.Directory,
	leaves LeaveReadModel, types LeaveTypeLoader, now func() time.Time, offsetMinutes int,
) MonthRegisterHandler {
	return MonthRegisterHandler{newRegisterSource(days, policies, holidays, directory, leaves, types, now, offsetMinutes)}
}

// Today is the business date the register treats as now.
func (h registerSource) Today() time.Time { return expiry.BusinessDay(h.now(), h.offset) }

// DayStart is the instant a business date begins.
func (h registerSource) DayStart(date time.Time) time.Time { return expiry.DayStart(date, h.offset) }

// Handle answers one date.
func (h DayRegisterHandler) Handle(ctx context.Context, q DayRegisterQuery) (DayRegister, error) {
	sheet, err := h.load(ctx, q.TenantID, q.Filter, q.Date, q.Date)
	if err != nil {
		return DayRegister{}, fmt.Errorf("day register: %w", err)
	}
	from := expiry.DayStart(q.Date, h.offset)
	firsts, err := h.signIns.ListFirstPerMember(ctx, q.TenantID, from, from.AddDate(0, 0, 1))
	if err != nil {
		return DayRegister{}, fmt.Errorf("day register: sign-ins: %w", err)
	}
	out := DayRegister{ByStatus: map[attendance.Status]int{}}
	rows := make([]DayRow, 0, len(sheet.members))
	for _, m := range sheet.members {
		status, day, code := sheet.status(m, q.Date)
		if status == attendance.StatusNotJoined || status == attendance.StatusLeft {
			continue
		}
		out.ByStatus[status]++
		if q.Status == "" || status == q.Status {
			rows = append(rows, DayRow{Member: m, Status: status, Day: day, FirstSignInAt: firsts[m.ID], LeaveTypeCode: code})
		}
	}
	out.Page, err = pageInMemory(rows, q.Sort, pagination.BindTenant(pagination.ListPeopleAttendanceRegister, q.TenantID), func(r DayRow) (int64, string, string) {
		switch q.Sort.Key {
		case "started:asc":
			if r.Day.StartedAt.IsZero() {
				return int64(^uint64(0) >> 1), "", r.Member.ID // not started sorts last
			}
			return r.Day.StartedAt.UnixMicro(), "", r.Member.ID
		case "worked:desc":
			return int64(r.Day.WorkedMinutes), "", r.Member.ID
		case "status:asc":
			return int64(slices.Index(attendance.Statuses(), r.Status)), "", r.Member.ID
		}
		return 0, strings.ToLower(r.Member.Name), r.Member.ID
	})
	return out, err
}

// Handle answers one month.
func (h MonthRegisterHandler) Handle(ctx context.Context, q MonthRegisterQuery) (MonthRegister, error) {
	last := q.Month.AddDate(0, 1, -1)
	sheet, err := h.load(ctx, q.TenantID, q.Filter, q.Month, last)
	if err != nil {
		return MonthRegister{}, fmt.Errorf("month register: %w", err)
	}
	var out MonthRegister
	for d := q.Month; !d.After(last); d = d.AddDate(0, 0, 1) {
		switch sheet.calendar.Kind(d) {
		case workdaypolicy.Holiday:
			out.Holidays++
		case workdaypolicy.WeeklyOff:
			out.WeeklyOffs++
		case workdaypolicy.Working:
		}
	}
	rows := make([]MonthRow, 0, len(sheet.members))
	for _, m := range sheet.members {
		row := MonthRow{Member: m}
		employed := false
		for d := q.Month; !d.After(last); d = d.AddDate(0, 0, 1) {
			status, day, code := sheet.status(m, d)
			employed = employed || status != attendance.StatusNotJoined && status != attendance.StatusLeft
			row.Days = append(row.Days, MonthDay{Date: d, Status: status, LateMinutes: day.LateMinutes, LeaveTypeCode: code})
			row.Totals.add(status, day.WorkedMinutes)
			out.Summary.add(status, day.WorkedMinutes)
		}
		if employed {
			rows = append(rows, row)
		}
	}
	out.Page, err = pageInMemory(rows, q.Sort, pagination.BindTenant(pagination.ListPeopleAttendanceMonth, q.TenantID), func(r MonthRow) (int64, string, string) {
		switch q.Sort.Key {
		case "present:desc":
			return int64(r.Totals.Present), "", r.Member.ID
		case "late:desc":
			return int64(r.Totals.Late), "", r.Member.ID
		case "absent:desc":
			return int64(r.Totals.Absent), "", r.Member.ID
		case "leave:desc":
			return int64(r.Totals.LeaveHalfDays), "", r.Member.ID
		}
		return 0, strings.ToLower(r.Member.Name), r.Member.ID
	})
	return out, err
}

// sheet is what a register's statuses are read from.
type sheet struct {
	members  []attendance.Member
	days     map[string]*attendance.Day // member + date
	calendar workdaypolicy.Calendar
	today    time.Time
	offset   int
	leave    map[string]leaveCover // member + date
}

// leaveCover is how much of a date approved leave takes, and under which type.
type leaveCover struct {
	part attendance.Leave
	code string
}

// addLeave marks each date of an approved request; two halves of one date make a full day.
func (s sheet) addLeave(r LeaveRow, code string, from, to time.Time) {
	for d := r.Request.From; !d.After(r.Request.To); d = d.AddDate(0, 0, 1) {
		if d.Before(from) || d.After(to) {
			continue
		}
		part := attendance.FullLeave
		if d.Equal(r.Request.From) && r.Request.FromHalf == leaveaccount.SecondHalf ||
			d.Equal(r.Request.To) && r.Request.ToHalf == leaveaccount.FirstHalf {
			part = attendance.HalfLeave
		}
		key := r.Member + d.Format(time.DateOnly)
		if was, ok := s.leave[key]; ok {
			part, code = min(part+was.part, attendance.FullLeave), was.code
		}
		s.leave[key] = leaveCover{part, code}
	}
}

// status is the date's status, stored day and, on a leave day, the leave type's code.
func (s sheet) status(m attendance.Member, date time.Time) (attendance.Status, DayView, string) {
	cover := s.leave[m.ID+date.Format(time.DateOnly)]
	in := attendance.StatusInput{
		Date: date, Today: s.today, Kind: s.calendar.Kind(date), Rules: s.calendar.Policy, JoinedOn: m.JoinedOn, Leave: cover.part,
	}
	// A day counts from the later of the account's and the employment's first day.
	if added := expiry.BusinessDay(m.JoinedAt, s.offset); added.After(in.JoinedOn) {
		in.JoinedOn = added
	}
	if !m.LeftAt.IsZero() {
		in.LeftOn = expiry.BusinessDay(m.LeftAt, s.offset)
	}
	var view DayView
	if d := s.days[m.ID+date.Format(time.DateOnly)]; d != nil {
		view = dayView(d)
		in.StartedAt, in.EndedAt, in.LateMinutes, in.WorkedMinutes = view.StartedAt, view.EndedAt, view.LateMinutes, view.WorkedMinutes
	}
	status := attendance.StatusOf(in)
	if status != attendance.StatusOnLeave && status != attendance.StatusHalfDayLeave {
		cover.code = ""
	}
	return status, view, cover.code
}

func (h registerSource) load(ctx context.Context, tenantID tenancy.ID, f RegisterFilter, from, to time.Time) (sheet, error) {
	all, err := h.staff.Members(ctx, tenantID)
	if err != nil {
		return sheet{}, fmt.Errorf("members: %w", err)
	}
	s := sheet{days: map[string]*attendance.Day{}, leave: map[string]leaveCover{}, today: h.Today(), offset: h.offset}
	for _, m := range all {
		if f.keeps(m) {
			s.members = append(s.members, m)
		}
	}
	if len(s.members) > MaxRegisterMembers {
		return sheet{}, ErrTooManyMembers
	}
	policy, err := h.policies.GetByID(ctx, tenantID)
	if err != nil {
		return sheet{}, fmt.Errorf("policy: %w", err)
	}
	holidays, err := h.holidays.ListInRange(ctx, tenantID, from, to)
	if err != nil {
		return sheet{}, fmt.Errorf("holidays: %w", err)
	}
	s.calendar = workdaypolicy.Calendar{Policy: policy.Settings(), Holidays: holiday.PublicNames(holidays)}
	days, err := h.days.ListBetween(ctx, tenantID, from, to)
	if err != nil {
		return sheet{}, fmt.Errorf("days: %w", err)
	}
	for _, d := range days {
		snap := d.Snapshot()
		s.days[snap.Member+snap.BusinessDate.Format(time.DateOnly)] = d
	}
	if err := h.loadLeave(ctx, tenantID, s, from, to); err != nil {
		return sheet{}, err
	}
	return s, nil
}

func (h registerSource) loadLeave(ctx context.Context, tenantID tenancy.ID, s sheet, from, to time.Time) error {
	rows, err := h.leaves.Overlapping(ctx, OverlapFilter{TenantID: tenantID, From: from, To: to, States: []leaveaccount.State{leaveaccount.Approved}})
	if err != nil {
		return fmt.Errorf("leave: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}
	types, err := h.types.ListAll(ctx, tenantID, false)
	if err != nil {
		return fmt.Errorf("leave types: %w", err)
	}
	codes := map[leavetype.ID]string{}
	for _, t := range types {
		codes[t.Snapshot().ID] = t.Snapshot().Code
	}
	for _, r := range rows {
		s.addLeave(r, codes[r.Request.TypeID], from, to)
	}
	return nil
}

// pageInMemory sorts rows by their (number, text, id), the number descending for a ":desc" sort, and
// answers the page after the cursor.
func pageInMemory[T any](rows []T, sort RegisterSort, binding pagination.Binding, key func(T) (int64, string, string)) (pagination.Page[T], error) { // arch-test:bare-any-generic — pure container; rows need not be comparable.
	desc := strings.HasSuffix(sort.Key, ":desc")
	compare := func(an int64, at, aid string, bn int64, bt, bid string) int {
		n := cmp.Compare(an, bn)
		if desc {
			n = -n
		}
		return cmp.Or(n, cmp.Compare(at, bt), cmp.Compare(aid, bid))
	}
	slices.SortFunc(rows, func(a, b T) int {
		an, at, aid := key(a)
		bn, bt, bid := key(b)
		return compare(an, at, aid, bn, bt, bid)
	})
	if c := sort.Cursor; c.ID != "" {
		var num int64
		var text string
		if c.Num != nil {
			num = *c.Num
		}
		if c.Text != nil {
			text = *c.Text
		}
		after := slices.IndexFunc(rows, func(r T) bool {
			n, t, id := key(r)
			return compare(n, t, id, num, text, c.ID) > 0
		})
		if after < 0 {
			after = len(rows)
		}
		rows = rows[after:]
	}
	page, err := pagination.BuildPage(rows, sort.PageSize, binding, func(r T) pagination.Cursor {
		n, t, id := key(r)
		c := pagination.Cursor{Key: sort.Key, ID: id}
		if strings.HasPrefix(sort.Key, "name:") {
			c.Text = &t
		} else {
			c.Num = &n
		}
		return c
	})
	if err != nil {
		return pagination.Page[T]{}, fmt.Errorf("page: %w", err)
	}
	return page, nil
}
