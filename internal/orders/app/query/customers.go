package query

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// ErrCustomerSearchTooBroad is returned when a customer-name search matches more leads than a list
// can bind ([MaxCustomerMatches]): the caller must type more of the name, never get a silently
// truncated list.
var ErrCustomerSearchTooBroad = errors.New("orders query: customer search matches too many leads")

// MaxCustomerMatches caps the leads a name search may bind into one list. A two-thousand-id array is
// still a single index-served read; past it the search is refused rather than cut.
const MaxCustomerMatches = 2000

// settings is what an Option configures on a query handler.
type settings struct {
	warner licenceWarner
	scopedListLog
	customers LeadDirectory
	policy    PolicyReader
	// backorders links a split order to its halves.
	backorders BackorderReader
	members    MemberNameReader
	gate       GateFactsReader
	team       TeamReader
}

// WithMemberNames wires the member directory an order's credit override names its overrider from
// (RCV-M27: the web shows a name, never asks for one).
func WithMemberNames(names MemberNameReader) Option {
	return func(s *settings) { s.members = names }
}

// nameOverriders fills CreditOverrideByName on the views that were confirmed past a credit hold, with
// one read of the member directory; without a directory the names stay empty.
func nameOverriders(ctx context.Context, names MemberNameReader, tid tenancy.ID, views []OrderView) error {
	if names == nil {
		return nil
	}
	var ids []string
	for _, v := range views {
		if v.CreditOverrideBy != "" {
			ids = append(ids, v.CreditOverrideBy)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	got, err := names.MemberNames(ctx, tenancy.ID(tid), ids)
	if err != nil {
		return fmt.Errorf("credit overrider names: %w", err)
	}
	for i := range views {
		views[i].CreditOverrideByName = got[views[i].CreditOverrideBy]
	}
	return nil
}

// WithPolicy wires Orders' replica of the commerce policy, the source of the company's business day
// (its UTC offset) the lists' placed-date filters are read in (RW2-3). Without it a placed-date filter
// is refused, never read as UTC.
func WithPolicy(policy PolicyReader) Option {
	return func(s *settings) { s.policy = policy }
}

// WithGateFacts wires the money facts the single order read judges the advance and the dispatch gate on.
func WithGateFacts(facts GateFactsReader) Option {
	return func(s *settings) { s.gate = facts }
}

// Option configures a query handler.
type Option func(*settings)

// WithCustomers wires the lead-contact directory, the source of every customer name and phone an
// order or quotation shows (LB-7) and of the customer-name search of the lists (LB-10). Without it a
// view carries no customer and a search is refused as unavailable.
func WithCustomers(dir LeadDirectory) Option {
	return func(s *settings) { s.customers = dir }
}

// customerNames is the handlers' use of the directory.
type customerNames struct{ dir LeadDirectory }

// contacts reads the contact of every distinct lead of a page in ONE call (never one per row). With no
// directory wired it answers an empty map.
func (c customerNames) contacts(ctx context.Context, tid tenancy.ID, leadIDs []string) (map[string]leadcontact.Contact, error) {
	if c.dir == nil || len(leadIDs) == 0 {
		return map[string]leadcontact.Contact{}, nil
	}
	distinct := slices.Clone(leadIDs)
	slices.Sort(distinct)
	distinct = slices.Compact(distinct)
	m, err := c.dir.Contacts(ctx, tenancy.ID(tid), distinct)
	if err != nil {
		return nil, fmt.Errorf("customer contacts: %w", err)
	}
	return m, nil
}

// fill sets the customer of every row from ONE directory read for the whole slice; rows are filled in
// place (the readers hand out fresh copies, and a single read passes a one-element slice).
func fill[V any](ctx context.Context, c customerNames, tid tenancy.ID, rows []V, leadOf func(*V) string, set func(*V, leadcontact.Contact)) error {
	ids := make([]string, len(rows))
	for i := range rows {
		ids[i] = leadOf(&rows[i])
	}
	contacts, err := c.contacts(ctx, tid, ids)
	if err != nil {
		return err
	}
	for i := range rows {
		set(&rows[i], contacts[leadOf(&rows[i])])
	}
	return nil
}

func (c customerNames) nameOrders(ctx context.Context, tid tenancy.ID, rows []OrderView) error {
	return fill(ctx, c, tid, rows,
		func(v *OrderView) string { return v.CustomerLeadID },
		func(v *OrderView, k leadcontact.Contact) { v.CustomerName, v.CustomerPhoneE164 = k.Name, k.PhoneE164 })
}

func (c customerNames) nameQuotations(ctx context.Context, tid tenancy.ID, rows []QuotationView) error {
	return fill(ctx, c, tid, rows,
		func(v *QuotationView) string { return v.CustomerLeadID },
		func(v *QuotationView, k leadcontact.Contact) {
			v.CustomerName, v.CustomerPhoneE164 = k.Name, k.PhoneE164
		})
}

// leadFilter is a list's lead filter: the scope's leads (restricted false = the whole company), narrowed
// to the leads whose name starts with query when a search is typed. The search runs INSIDE the scope
// (the scope's members are bound into the statement), so the [MaxCustomerMatches] cap counts only the
// leads the caller may see: a restricted caller is never refused because of leads outside their scope,
// and the refusal tells them nothing about those leads. The result is always restricted when a search
// ran (an empty list then means "nothing matches"). maxMatches is the most matches the list takes: [MaxCustomerMatches] for a list that
// binds them, [MaxReceiptSearchCustomers] for the receipts list, which walks them.
func (c customerNames) leadFilter(ctx context.Context, tid tenancy.ID, query string, scope leadscope.Scope, leads LeadSource, maxMatches int) (ids []string, restricted bool, err error) {
	return c.searchFilter(ctx, tid, CustomerSearch{Name: query}, scope, leads, maxMatches)
}

// MaxContactMatches caps the leads a phone or GSTIN search of the customers list may bind.
const MaxContactMatches = 500

// CustomerSearch finds customers through their leads by one of a name prefix, a phone prefix or a GSTIN (the port
// lets only one through). The zero value searches nothing.
type CustomerSearch struct{ Name, Phone, GSTIN string }

func (s CustomerSearch) asked() bool { return s != CustomerSearch{} }

// find runs the search, company-wide (members nil) or inside the members' leads.
func (s CustomerSearch) find(ctx context.Context, dir LeadDirectory, tid tenancy.ID, members []string, limit int) ([]string, error) {
	scoped := members != nil
	switch {
	case s.Phone != "" && scoped:
		return dir.SearchByPhoneAssignedTo(ctx, tid, s.Phone, members, limit)
	case s.Phone != "":
		return dir.SearchByPhone(ctx, tid, s.Phone, limit)
	case s.GSTIN != "" && scoped:
		return dir.SearchByGSTINAssignedTo(ctx, tid, s.GSTIN, members, limit)
	case s.GSTIN != "":
		return dir.SearchByGSTIN(ctx, tid, s.GSTIN, limit)
	case scoped:
		return dir.SearchByNameAssignedTo(ctx, tid, s.Name, members, limit)
	}
	return dir.SearchByName(ctx, tid, s.Name, limit)
}

// matches is find with the cap: more than maxMatches leads is [ErrCustomerSearchTooBroad], never a cut list.
func (c customerNames) matches(ctx context.Context, tid tenancy.ID, s CustomerSearch, members []string, maxMatches int) ([]string, error) {
	if c.dir == nil {
		return nil, errors.New("customer search needs the lead directory wired")
	}
	ids, err := s.find(ctx, c.dir, tenancy.ID(tid), members, maxMatches+1)
	if err != nil {
		return nil, fmt.Errorf("customer search: %w", err)
	}
	if len(ids) > maxMatches {
		return nil, ErrCustomerSearchTooBroad
	}
	return ids, nil
}

// searchFilter is [customerNames.leadFilter] for any [CustomerSearch].
func (c customerNames) searchFilter(ctx context.Context, tid tenancy.ID, s CustomerSearch, scope leadscope.Scope, leads LeadSource, maxMatches int) (ids []string, restricted bool, err error) {
	if !s.asked() {
		return leadIDsInScope(ctx, scope, leads, tenancy.ID(tid))
	}
	var members []string
	if !scope.Unrestricted() {
		if scope.MemberCount() == 0 {
			return nil, true, nil // the scope sees no lead: nothing to search
		}
		members = scope.Members()
	}
	ids, err = c.matches(ctx, tid, s, members, maxMatches)
	if err != nil {
		return nil, true, err
	}
	return ids, true, nil
}
