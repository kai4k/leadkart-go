// Package emailchangetest provides the in-memory FakeRepository implementing
// [emailchange.Repository] (ADR 0062: a faithful fake, one per test).
package emailchangetest

import (
	"cmp"
	"context"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// FakeRepository honours the contract: the zero tenant sees every company, any other
// tenant only its own rows; one pending request per person; events are drained on write
// and kept in Events.
type FakeRepository struct {
	requests map[emailchange.ID]*emailchange.Request
	// Events is every event a write drained, in order.
	Events []emailchange.Event
}

// NewFakeRepository returns an empty repository.
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{requests: map[emailchange.ID]*emailchange.Request{}}
}

func visible(tenantID tenant.ID, r *emailchange.Request) bool {
	return tenantID.IsZero() || r.TenantID() == tenantID
}

// Add satisfies [emailchange.Repository].
func (f *FakeRepository) Add(_ context.Context, r *emailchange.Request) error {
	for _, got := range f.requests {
		if got.PersonID() == r.PersonID() && got.State() == emailchange.StatePending {
			return emailchange.ErrPendingExists
		}
	}
	f.requests[r.ID()] = r
	f.Events = append(f.Events, r.PullEvents()...)
	return nil
}

// UpdateByID satisfies [emailchange.Repository].
func (f *FakeRepository) UpdateByID(_ context.Context, tenantID tenant.ID, id emailchange.ID, fn func(*emailchange.Request) (bool, error)) error {
	r, ok := f.requests[id]
	if !ok || !visible(tenantID, r) {
		return emailchange.ErrNotFound
	}
	snap := snapshot(r)
	write, err := fn(r)
	if err != nil || !write {
		f.requests[id] = emailchange.UnmarshalFromDB(snap) // a refused change is rolled back
		return err
	}
	f.Events = append(f.Events, r.PullEvents()...)
	return nil
}

// GetByID satisfies [emailchange.Repository].
func (f *FakeRepository) GetByID(_ context.Context, tenantID tenant.ID, id emailchange.ID) (*emailchange.Request, error) {
	r, ok := f.requests[id]
	if !ok || !visible(tenantID, r) {
		return nil, emailchange.ErrNotFound
	}
	return emailchange.UnmarshalFromDB(snapshot(r)), nil
}

// GetPendingForPerson satisfies [emailchange.Repository].
func (f *FakeRepository) GetPendingForPerson(_ context.Context, tenantID tenant.ID, personID person.ID) (*emailchange.Request, error) {
	for _, r := range f.requests {
		if r.PersonID() == personID && r.State() == emailchange.StatePending && visible(tenantID, r) {
			return emailchange.UnmarshalFromDB(snapshot(r)), nil
		}
	}
	return nil, emailchange.ErrNotFound
}

// ListPending satisfies [emailchange.Repository]: oldest first.
func (f *FakeRepository) ListPending(_ context.Context, tenantID tenant.ID, approver emailchange.Approver, pageSize int, cursor pagination.Cursor) (pagination.Page[*emailchange.Request], error) {
	return f.page(func(r *emailchange.Request) bool {
		anyApprover := approver == "" && tenantID.IsZero()
		return visible(tenantID, r) && r.State() == emailchange.StatePending && (anyApprover || r.Approver() == approver)
	}, false, pageSize, cursor, pendingBind(tenantID))
}

// ListByRequester satisfies [emailchange.Repository]: newest first.
func (f *FakeRepository) ListByRequester(_ context.Context, tenantID tenant.ID, requester membership.ID, pageSize int, cursor pagination.Cursor) (pagination.Page[*emailchange.Request], error) {
	return f.page(func(r *emailchange.Request) bool {
		return visible(tenantID, r) && r.RequesterMembershipID() == requester
	}, true, pageSize, cursor, pagination.BindTenant(pagination.ListIdentityMyEmailChangeRequests, tenantID))
}

func (f *FakeRepository) page(keep func(*emailchange.Request) bool, newestFirst bool, pageSize int, cursor pagination.Cursor, bind pagination.Binding) (pagination.Page[*emailchange.Request], error) {
	var all []*emailchange.Request
	for _, r := range f.requests {
		if keep(r) {
			all = append(all, r)
		}
	}
	order := func(a, b *emailchange.Request) int {
		return cmp.Or(a.CreatedAt().Compare(b.CreatedAt()), cmp.Compare(a.ID(), b.ID()))
	}
	slices.SortFunc(all, order)
	if newestFirst {
		slices.Reverse(all)
	}
	var items []*emailchange.Request
	for _, r := range all {
		if cursor.ID != "" {
			c := cmp.Or(r.CreatedAt().Compare(cursor.SortValue), cmp.Compare(string(r.ID()), cursor.ID))
			if (newestFirst && c >= 0) || (!newestFirst && c <= 0) {
				continue
			}
		}
		items = append(items, emailchange.UnmarshalFromDB(snapshot(r)))
	}
	return pagination.BuildPage(items, pageSize, bind, func(r *emailchange.Request) pagination.Cursor {
		return pagination.Cursor{SortValue: r.CreatedAt(), ID: r.ID().String()}
	})
}

func snapshot(r *emailchange.Request) emailchange.Snapshot {
	return emailchange.Snapshot{
		ID: r.ID(), TenantID: r.TenantID(), Requester: r.RequesterMembershipID(), PersonID: r.PersonID(),
		CurrentEmail: r.CurrentEmail(), NewEmail: r.NewEmail(), Reason: r.Reason(), Approver: r.Approver(),
		State: r.State(), DecidedBy: r.DecidedBy(), DecidedAt: r.DecidedAt(), DecisionReason: r.DecisionReason(),
		CancelCause: r.CancelCause(), CreatedAt: r.CreatedAt(), UpdatedAt: r.UpdatedAt(),
	}
}

var _ emailchange.Repository = (*FakeRepository)(nil)

// pendingBind is the pending list's cursor binding: staff (no tenant) read every company's, a company's approver their own.
func pendingBind(tenantID tenant.ID) pagination.Binding {
	if tenantID.IsZero() {
		return pagination.BindPlatform(pagination.ListIdentityStaffEmailChangeRequests)
	}
	return pagination.BindTenant(pagination.ListIdentityEmailChangeRequests, tenantID)
}
