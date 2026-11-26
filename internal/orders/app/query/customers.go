package query

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrCustomerSearchTooBroad is returned when a customer-name search matches more leads than a list
// can bind ([maxCustomerMatches]): the caller must type more of the name, never get a silently
// truncated list.
var ErrCustomerSearchTooBroad = errors.New("orders query: customer search matches too many leads")

// maxCustomerMatches caps the leads a name search may bind into one list. A two-thousand-id array is
// still a single index-served read; past it the search is refused rather than cut.
const maxCustomerMatches = 2000

// settings is what an Option configures on a query handler.
type settings struct {
	scopedListLog
	customers leadcontact.Directory
}

// Option configures a query handler.
type Option func(*settings)

// ListOption configures a list handler (the name the list constructors have always taken).
type ListOption = Option

// WithCustomers wires the lead-contact directory, the source of every customer name and phone an
// order or quotation shows (LB-7) and of the customer-name search of the lists (LB-10). Without it a
// view carries no customer and a search is refused as unavailable.
func WithCustomers(dir leadcontact.Directory) Option {
	return func(s *settings) { s.customers = dir }
}

// customerNames is the handlers' use of the directory.
type customerNames struct{ dir leadcontact.Directory }

// contacts reads the contact of every distinct lead of a page in ONE call (never one per row). With no
// directory wired it answers an empty map.
func (c customerNames) contacts(ctx context.Context, tid tenant.ID, leadIDs []string) (map[string]leadcontact.Contact, error) {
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
func fill[V any](ctx context.Context, c customerNames, tid tenant.ID, rows []V, leadOf func(*V) string, set func(*V, leadcontact.Contact)) error {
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

func (c customerNames) nameOrders(ctx context.Context, tid tenant.ID, rows []OrderView) error {
	return fill(ctx, c, tid, rows,
		func(v *OrderView) string { return v.CustomerLeadID },
		func(v *OrderView, k leadcontact.Contact) { v.CustomerName, v.CustomerPhoneE164 = k.Name, k.PhoneE164 })
}

func (c customerNames) nameQuotations(ctx context.Context, tid tenant.ID, rows []QuotationView) error {
	return fill(ctx, c, tid, rows,
		func(v *QuotationView) string { return v.CustomerLeadID },
		func(v *QuotationView, k leadcontact.Contact) {
			v.CustomerName, v.CustomerPhoneE164 = k.Name, k.PhoneE164
		})
}

// narrow applies a customer-name search to the scope's lead filter: the leads that match the name AND
// are in scope. query "" leaves the filter as it is. The result is always restricted when a search
// ran (an empty list then means "nothing matches").
func (c customerNames) narrow(ctx context.Context, tid tenant.ID, query string, scopeIDs []string, restricted bool) (ids []string, nowRestricted bool, err error) {
	if query == "" {
		return scopeIDs, restricted, nil
	}
	if c.dir == nil {
		return nil, true, errors.New("customer search needs the lead directory wired")
	}
	matches, err := c.dir.SearchByName(ctx, tenancy.ID(tid), query, maxCustomerMatches+1)
	if err != nil {
		return nil, true, fmt.Errorf("customer search: %w", err)
	}
	if len(matches) > maxCustomerMatches {
		return nil, true, ErrCustomerSearchTooBroad
	}
	if !restricted {
		return matches, true, nil
	}
	inScope := make(map[string]struct{}, len(scopeIDs))
	for _, id := range scopeIDs {
		inScope[id] = struct{}{}
	}
	both := matches[:0:0]
	for _, id := range matches {
		if _, ok := inScope[id]; ok {
			both = append(both, id)
		}
	}
	return both, true, nil
}
