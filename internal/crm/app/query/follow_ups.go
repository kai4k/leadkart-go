package query

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

// ErrSearchTooBroad is a name or phone search that names more leads than a follow-ups read can take
// ([MaxSearchedLeads]): the caller types more.
var ErrSearchTooBroad = errors.New("crm follow-ups: the search names too many leads")

// MaxSearchedLeads is the most leads a name or phone search may name for one follow-ups read.
const MaxSearchedLeads = 500

// FollowUpLister reads one keyset page of the pending reminders in the sort's order.
type FollowUpLister interface {
	ListFollowUps(ctx context.Context, tenantID tenancy.ID, f reminder.FollowUpFilter, sort listquery.Sort, c pagination.Cursor, pageSize int) (pagination.Page[*reminder.Reminder], error)
}

// LeadContactReader names a page of leads (the rows of a list that shows who to call).
type LeadContactReader interface {
	Contacts(ctx context.Context, tenantID tenancy.ID, leadIDs []string) (map[string]leadcontact.Contact, error)
}

// LeadSearcher finds leads by name or by phone digits (already read by the port, never parsed twice), ids only, inside the caller's lead scope (nil = the company; the
// members of the scope and the unassigned-pool entry otherwise), so the cap counts only what the caller may see.
type LeadSearcher interface {
	FindByName(ctx context.Context, tenantID tenancy.ID, query string, scope []string, limit int) ([]string, error)
	FindByPhone(ctx context.Context, tenantID tenancy.ID, digits string, scope []string, limit int) ([]string, error)
}

// The due buckets of the worklist, on the company's business day.
const (
	DueOverdue  = "overdue"  // before now
	DueToday    = "today"    // from now to the end of today
	DueUpcoming = "upcoming" // after today
)

// DueBuckets is the offered `due` values.
func DueBuckets() []string { return []string{DueOverdue, DueToday, DueUpcoming} }

// ListFollowUpsQuery is the follow-ups worklist: a pending reminders page with the lead each belongs to.
type ListFollowUpsQuery struct {
	TenantID tenancy.ID
	Cursor   pagination.Cursor
	PageSize int
	Sort     listquery.Sort

	Due       string              // a due bucket, "" = off
	DueDays   listquery.DateRange // civil dates on the company's business day, inclusive
	Types     []string
	Owners    listquery.OwnerQuery // the member a reminder reminds (`owner`, or the `team` under one)
	Mine      string
	LeadID    string
	LeadScope []string // nil = unrestricted
	Name      string   // a lead's name starts with it
	Phone     string   // a lead's number starts with these digits
}

// ListFollowUpsHandler runs the worklist.
type ListFollowUpsHandler struct {
	reminders FollowUpLister
	contacts  LeadContactReader
	search    LeadSearcher
	team      TeamReader
	business  BusinessDayReader
	now       func() time.Time
}

// NewListFollowUpsHandler wires the handler; team may be nil only when no list asks for a `team` filter, search when none
// asks for a `name` or `phone` one.
func NewListFollowUpsHandler(reminders FollowUpLister, contacts LeadContactReader, search LeadSearcher, team TeamReader, business BusinessDayReader, now func() time.Time) ListFollowUpsHandler {
	if reminders == nil || contacts == nil || business == nil || now == nil {
		panic("query: NewListFollowUpsHandler reminders, contacts, search, business day and clock required")
	}
	return ListFollowUpsHandler{reminders: reminders, contacts: contacts, search: search, team: team, business: business, now: now}
}

// Handle returns the page, each row naming its lead.
func (h ListFollowUpsHandler) Handle(ctx context.Context, q ListFollowUpsQuery) (pagination.Page[ReminderView], error) {
	f, none, err := h.filter(ctx, q)
	if err != nil {
		return pagination.Page[ReminderView]{}, err
	}
	if none {
		return pagination.Page[ReminderView]{Items: []ReminderView{}}, nil
	}
	page, err := h.reminders.ListFollowUps(ctx, q.TenantID, f, q.Sort, q.Cursor, pagination.ClampPageSize(q.PageSize))
	if err != nil {
		return pagination.Page[ReminderView]{}, fmt.Errorf("crm list_follow_ups: %w", err)
	}
	return h.view(ctx, q.TenantID, page)
}

// Count reads the list's own pages until limit rows.
// shortcut: walks pages of 200 instead of one capped count statement, so the walk's predicate is written once; give
// it its own statement if asking for a file of many thousands of reminders gets slow.
func (h ListFollowUpsHandler) Count(ctx context.Context, q ListFollowUpsQuery, limit int) (int, error) {
	f, none, err := h.filter(ctx, q)
	if err != nil || none {
		return 0, err
	}
	n, c := 0, pagination.Cursor{}
	for {
		page, err := h.reminders.ListFollowUps(ctx, q.TenantID, f, q.Sort, c, pagination.MaxPageSize)
		if err != nil {
			return 0, fmt.Errorf("crm list_follow_ups: count: %w", err)
		}
		if n += len(page.Items); n >= limit {
			return limit, nil
		}
		if !page.HasMore {
			return n, nil
		}
		c, err = pagination.DecodeFor(page.NextCursor, pagination.BindTenant(pagination.ListCrmFollowUps, q.TenantID), q.Sort.String(), pagination.ValueTime)
		if err != nil {
			return 0, fmt.Errorf("crm list_follow_ups: count: %w", err)
		}
	}
}

// filter resolves the query into the repository's; none means nobody, or no such lead: an empty list.
func (h ListFollowUpsHandler) filter(ctx context.Context, q ListFollowUpsQuery) (reminder.FollowUpFilter, bool, error) {
	f := reminder.FollowUpFilter{Mine: q.Mine, LeadScope: q.LeadScope, Types: q.Types}
	if q.TenantID.IsZero() {
		return f, false, errors.New("crm list_follow_ups: tenant id required")
	}
	if err := h.owners(ctx, q, &f); err != nil {
		return f, false, err
	}
	if err := h.due(ctx, q, &f); err != nil {
		return f, false, err
	}
	leadIDs, err := h.leads(ctx, q)
	if err != nil {
		return f, false, err
	}
	f.LeadIDs = leadIDs
	return f, f.Owners != nil && len(f.Owners) == 0 || f.LeadIDs != nil && len(f.LeadIDs) == 0, nil
}

// owners resolves `owner` and the `team` subtree under one into the members a reminder reminds (nil = off).
func (h ListFollowUpsHandler) owners(ctx context.Context, q ListFollowUpsQuery, f *reminder.FollowUpFilter) error {
	if len(q.Owners.Owners) == 0 && q.Owners.Team == "" {
		return nil
	}
	owners := slices.Clone(q.Owners.Owners)
	if q.Owners.Team != "" {
		if h.team == nil {
			return errors.New("crm list_follow_ups: a team filter needs a team reader")
		}
		nodes, err := h.team.Subtree(ctx, tenancy.ID(q.TenantID), q.Owners.Team)
		if err != nil {
			return fmt.Errorf("crm list_follow_ups: team: %w", err)
		}
		for _, n := range nodes {
			owners = append(owners, n.ID)
		}
	}
	slices.Sort(owners)
	f.Owners = slices.Compact(owners)
	if f.Owners == nil {
		f.Owners = []string{} // a team of nobody: an empty page, never "filter off"
	}
	return nil
}

// due turns the bucket and the civil date range into the instants they span on the business day.
func (h ListFollowUpsHandler) due(ctx context.Context, q ListFollowUpsQuery, f *reminder.FollowUpFilter) error {
	if q.Due == "" && q.DueDays.From == nil && q.DueDays.To == nil {
		return nil
	}
	offset, err := h.business.OffsetMinutes(ctx, q.TenantID)
	if err != nil {
		return fmt.Errorf("crm list_follow_ups: business day: %w", err)
	}
	now := h.now()
	tomorrow := expiry.DayStart(expiry.BusinessDay(now, offset).AddDate(0, 0, 1), offset)
	if q.DueDays.From != nil {
		v := expiry.DayStart(*q.DueDays.From, offset)
		f.DueFrom = &v
	}
	if q.DueDays.To != nil {
		v := expiry.DayStart(q.DueDays.To.AddDate(0, 0, 1), offset)
		f.DueTo = &v
	}
	switch q.Due {
	case DueOverdue:
		f.DueTo = earliest(f.DueTo, now)
	case DueToday:
		f.DueFrom, f.DueTo = latest(f.DueFrom, now), earliest(f.DueTo, tomorrow)
	case DueUpcoming:
		f.DueFrom = latest(f.DueFrom, tomorrow)
	}
	return nil
}

// leads is the leads the read is limited to: the one named, the ones a name or phone search found, or
// both (the intersection). nil is no limit.
func (h ListFollowUpsHandler) leads(ctx context.Context, q ListFollowUpsQuery) ([]string, error) {
	var ids []string
	limited := false
	if q.LeadID != "" {
		ids, limited = []string{q.LeadID}, true
	}
	if (q.Name != "" || q.Phone != "") && h.search == nil {
		return nil, errors.New("crm list_follow_ups: no lead search wired")
	}
	for _, s := range []struct {
		text string
		find func(context.Context, tenancy.ID, string, int) ([]string, error)
	}{{q.Name, h.searchName(q.LeadScope)}, {q.Phone, h.searchPhone(q.LeadScope)}} {
		if s.text == "" {
			continue
		}
		found, err := s.find(ctx, tenancy.ID(q.TenantID), s.text, MaxSearchedLeads+1)
		if err != nil {
			return nil, fmt.Errorf("crm list_follow_ups: lead search: %w", err)
		}
		if len(found) > MaxSearchedLeads {
			return nil, ErrSearchTooBroad
		}
		if limited {
			found = slices.DeleteFunc(found, func(id string) bool { return !slices.Contains(ids, id) })
		}
		ids, limited = found, true
	}
	if limited && ids == nil {
		ids = []string{}
	}
	return ids, nil
}

// view projects the page and names each reminder's lead in one read.
func (h ListFollowUpsHandler) view(ctx context.Context, tid tenancy.ID, page pagination.Page[*reminder.Reminder]) (pagination.Page[ReminderView], error) {
	views, err := followUpViews(ctx, h.contacts, tid, page.Items)
	if err != nil {
		return pagination.Page[ReminderView]{}, err
	}
	return pagination.Page[ReminderView]{Items: views, HasMore: page.HasMore, NextCursor: page.NextCursor}, nil
}

// followUpViews projects reminders to worklist rows, naming every reminder's lead in one read: the row of the
// list and of a write that answers it.
func followUpViews(ctx context.Context, contacts LeadContactReader, tid tenancy.ID, items []*reminder.Reminder) ([]ReminderView, error) {
	ids := make([]string, 0, len(items))
	for _, r := range items {
		ids = append(ids, r.LeadID().String())
	}
	named, err := contacts.Contacts(ctx, tenancy.ID(tid), ids)
	if err != nil {
		return nil, fmt.Errorf("crm follow-ups: lead contacts: %w", err)
	}
	views := make([]ReminderView, 0, len(items))
	for _, r := range items {
		v := reminderToView(r)
		c := named[v.LeadID]
		v.LeadName, v.LeadPhoneE164, v.LeadCity = c.Name, c.PhoneE164, c.City
		views = append(views, v)
	}
	return views, nil
}

func earliest(a *time.Time, b time.Time) *time.Time {
	if a != nil && a.Before(b) {
		return a
	}
	return &b
}

func latest(a *time.Time, b time.Time) *time.Time {
	if a != nil && a.After(b) {
		return a
	}
	return &b
}

// searchName and searchPhone bind the caller's lead scope to the search.
func (h ListFollowUpsHandler) searchName(scope []string) func(context.Context, tenancy.ID, string, int) ([]string, error) {
	return func(ctx context.Context, t tenancy.ID, q string, limit int) ([]string, error) {
		return h.search.FindByName(ctx, t, q, scope, limit)
	}
}

func (h ListFollowUpsHandler) searchPhone(scope []string) func(context.Context, tenancy.ID, string, int) ([]string, error) {
	return func(ctx context.Context, t tenancy.ID, q string, limit int) ([]string, error) {
		return h.search.FindByPhone(ctx, t, q, scope, limit)
	}
}
