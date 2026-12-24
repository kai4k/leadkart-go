// Package crmleadtest provides the in-memory FakeRepository implementing
// [crmlead.Repository]. Used by app-layer handler tests + downstream
// integration scenarios that need a working CrmLead store without a
// Postgres dependency.
//
// TDL CANON (ThreeDotsLabs Wild Workouts + "Go with the Domain"):
//
//   - The fake lives in a sibling package <aggregate>test/, co-located
//     with the domain aggregate it implements an interface from. Same
//     visibility surface as the aggregate itself; no special test-side
//     plumbing.
//   - The fake is a FAITHFUL implementation of [crmlead.Repository] —
//     not a mock-with-canned-responses. It honors every contract
//     guarantee: ErrNotFound on missing IDs, source-purchase-id
//     idempotency lookup (mirrors the subscriber path's at-most-once
//     check), and append-only drain of aggregate events into a
//     per-lead emitted-events slice for assertions. Cross-tenant
//     reads return ErrNotFound (mirrors the SQL adapter's RLS-bound
//     behavior).
//   - Single-test-owner pattern: each test creates its OWN
//     FakeRepository via [NewFakeRepository] — no shared mutable state
//     across tests. t.Parallel is naturally safe because no two tests
//     share the same fake instance. This is TDL canon: fakes don't
//     need sync primitives because they're per-test, and putting sync
//     in domain-co-located test packages would trip
//     TestArch_NoGoroutinesInDomain (domain layer is concurrency-free
//     by design — Bryan Mills "Rethinking Concurrency Patterns").
//
// Why fakes, not mocks: per TDL "Go with the Domain" ch. 8, mocks
// couple the test to the call-pattern of the SUT (Subject Under Test);
// fakes couple to the CONTRACT. Refactoring the SUT to use the
// interface differently breaks mock-tests but leaves fake-tests
// green. The contract is the load-bearing thing.
package crmleadtest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/listquery"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// FakeRepository is the in-memory implementation of
// [crmlead.Repository]. Zero-value-NOT-usable — construct via
// [NewFakeRepository] so the internal maps are initialised.
// Single-test-owner: do NOT share one instance across tests; each test
// creates its own.
type FakeRepository struct {
	// ByID is the live lead index. CrmLeads are not row-level soft-
	// deleted at slice 1; every Add lands here.
	ByID map[crmlead.ID]*crmlead.CrmLead

	// ByPurchase is the (source_purchase_id) → ID index. Mirrors the
	// adapter's `GetBySourcePurchaseID` index lookup — the subscriber
	// path uses it to detect at-most-once-per-purchase ingestion.
	ByPurchase map[string]crmlead.ID

	// EmittedEventsByLead captures the per-lead events drained via
	// PullEvents on each Add / committed UpdateByID. Tests assert on
	// the recorded slice to verify the integration-event surface.
	EmittedEventsByLead map[crmlead.ID][]crmlead.Event
}

// NewFakeRepository returns an empty in-memory CrmLead repository.
// Single-test-owner — each test should construct its own instance;
// do NOT share one fake across parallel tests (no internal sync).
func NewFakeRepository() *FakeRepository {
	return &FakeRepository{
		ByID:                map[crmlead.ID]*crmlead.CrmLead{},
		ByPurchase:          map[string]crmlead.ID{},
		EmittedEventsByLead: map[crmlead.ID][]crmlead.Event{},
	}
}

// Compile-time interface conformance gate. Drift in
// [crmlead.Repository] (a method renamed, signature changed) breaks
// at build time before any test runs.
var _ crmlead.Repository = (*FakeRepository)(nil)

// Add persists a brand-new CrmLead. Returns a generic "already exists"
// error on ID collision (programmer-error path — UUIDv7 generation
// guarantees no collisions in practice). Returns a
// "source_purchase_id collision" error when an existing lead already
// references the same purchase — mirrors the adapter's UNIQUE-violation
// surface for the (source_purchase_id) partial unique index that
// underpins the subscriber's at-most-once guard.
//
// Drains aggregate events via PullEvents into
// [FakeRepository.EmittedEventsByLead] so tests can assert on the
// integration-event shape without a real outbox.
func (r *FakeRepository) Add(_ context.Context, l *crmlead.CrmLead) error {

	if _, exists := r.ByID[l.ID()]; exists {
		return errors.New("fake: lead already exists")
	}
	if l.SourcePurchaseID() != "" {
		if _, dup := r.ByPurchase[l.SourcePurchaseID()]; dup {
			return errors.New("fake: source_purchase_id collision")
		}
		r.ByPurchase[l.SourcePurchaseID()] = l.ID()
	}
	r.ByID[l.ID()] = l
	r.EmittedEventsByLead[l.ID()] = append(r.EmittedEventsByLead[l.ID()], l.PullEvents()...)
	return nil
}

// AddMany mirrors the adapter's chunk insert: every lead of tenantID, all or none. A present phone is
// [crmlead.ErrPhoneTaken] when another lead of the chunk, or a lead of the company that is not a
// purchased one, holds it: uq_crm_leads_tenant_manual_phone leaves purchased leads out (the marketplace
// may sell one number twice), so the adapter lands an imported customer beside a purchased lead of the
// same phone, and so does the fake (a caller that must not, the workbook import, asks ListByPhones).
func (r *FakeRepository) AddMany(ctx context.Context, tenantID tenancy.ID, ls []*crmlead.CrmLead) error {
	seen := map[string]bool{}
	seenKeys := map[string]bool{}
	for _, l := range ls {
		if l.TenantID() != tenantID {
			return errors.New("fake: a lead of another tenant in the chunk")
		}
		if o := l.Origin(); o != nil {
			if seenKeys[string(l.ImportKind())+"/"+o.SourceKey] || r.keyHeld(tenantID, l.ImportKind(), o.SourceKey) {
				return crmlead.ErrSourceKeyTaken
			}
			seenKeys[string(l.ImportKind())+"/"+o.SourceKey] = true
		}
		phone := l.Profile().PhoneE164
		if phone == "" {
			continue
		}
		if seen[phone] || r.uniquePhoneHeld(tenantID, phone) {
			return crmlead.ErrPhoneTaken
		}
		seen[phone] = true
	}
	for _, l := range ls {
		if err := r.Add(ctx, l); err != nil {
			return err
		}
	}
	return nil
}

// UpdateByID loads (scoped to tenantID), mutates via fn, then either
// persists (commit=true) or rolls back (commit=false / err). Returns
// [crmlead.ErrNotFound] when the row doesn't exist OR belongs to a
// different tenant — mirrors the SQL adapter's RLS-bound behavior.
//
// On commit, drains the aggregate's events into
// [FakeRepository.EmittedEventsByLead]. On abort, drains-and-discards
// to keep the aggregate's internal event buffer clean (mirrors the
// adapter which only writes-to-outbox when the surrounding tx commits).
//
// fn works on a copy of the lead: a (false, nil) or an error leaves the stored lead as it was, as the adapter's
// rolled-back transaction does. (The copy is shallow: a slice or map the aggregate holds is shared.)
func (r *FakeRepository) UpdateByID(_ context.Context, tenantID tenancy.ID, id crmlead.ID, fn func(*crmlead.CrmLead) (bool, error)) error {

	l, ok := r.ByID[id]
	if !ok {
		return crmlead.ErrNotFound
	}
	if l.TenantID() != tenantID {
		return crmlead.ErrNotFound
	}
	cp := *l
	persist, err := fn(&cp)
	if err != nil {
		return err
	}
	if persist {
		r.EmittedEventsByLead[id] = append(r.EmittedEventsByLead[id], cp.PullEvents()...)
		for _, link := range cp.PullPurchaseLinks() {
			r.ByPurchase[link.PurchaseID] = id
		}
		*l = cp
	}
	return nil
}

// GetByID returns the lead from the supplied tenant or
// [crmlead.ErrNotFound]. Leads outside the tenant are hidden —
// mirrors the SQL adapter's RLS-bound behavior.
func (r *FakeRepository) GetByID(_ context.Context, tenantID tenancy.ID, id crmlead.ID) (*crmlead.CrmLead, error) {

	l, ok := r.ByID[id]
	if !ok {
		return nil, crmlead.ErrNotFound
	}
	if l.TenantID() != tenantID {
		return nil, crmlead.ErrNotFound
	}
	return l, nil
}

// GetBySourcePurchaseID returns the lead minted from the supplied
// Platform purchase event under the supplied tenant scope, or
// [crmlead.ErrNotFound] when no such lead exists in that tenant.
// Underpins the subscriber's at-most-once-per-purchase idempotency
// check.
func (r *FakeRepository) GetBySourcePurchaseID(_ context.Context, tenantID tenancy.ID, purchaseID string) (*crmlead.CrmLead, error) {

	id, ok := r.ByPurchase[purchaseID]
	if !ok {
		return nil, crmlead.ErrNotFound
	}
	l, ok := r.ByID[id]
	if !ok {
		return nil, crmlead.ErrNotFound
	}
	if l.TenantID() != tenantID {
		return nil, crmlead.ErrNotFound
	}
	return l, nil
}

var _ crmlead.PhoneFinder = (*FakeRepository)(nil)

// FindByPhone mirrors the adapter: the oldest lead of the tenant holding phone, other than except,
// or [crmlead.ErrNotFound].
func (r *FakeRepository) FindByPhone(_ context.Context, tenantID tenancy.ID, phone string, except crmlead.ID) (crmlead.PhoneHolder, error) {
	if phone == "" { // no lead holds "no phone" (the adapter: a NULL phone equals nothing)
		return crmlead.PhoneHolder{}, crmlead.ErrNotFound
	}
	var oldest *crmlead.CrmLead
	for _, l := range r.ByID {
		if l.TenantID() != tenantID || l.ID() == except || l.Profile().PhoneE164 != phone {
			continue
		}
		if oldest == nil || l.CreatedAt().Before(oldest.CreatedAt()) {
			oldest = l
		}
	}
	if oldest == nil {
		return crmlead.PhoneHolder{}, crmlead.ErrNotFound
	}
	return crmlead.PhoneHolder{LeadID: oldest.ID(), AssigneeMembershipID: oldest.AssigneeMembershipID()}, nil
}

// uniquePhoneHeld mirrors uq_crm_leads_tenant_manual_phone: a lead of tenantID that is not a purchased one
// holds phone.
func (r *FakeRepository) uniquePhoneHeld(tenantID tenancy.ID, phone string) bool {
	for _, l := range r.ByID {
		if l.TenantID() == tenantID && l.SourcePurchaseID() == "" && l.Profile().PhoneE164 == phone {
			return true
		}
	}
	return false
}

// ListByPhones mirrors the adapter: for each phone some lead of tenantID holds, the oldest such lead
// (by created at, then id), purchased leads included; "" is held by nobody.
func (r *FakeRepository) ListByPhones(_ context.Context, tenantID tenancy.ID, phones []string) (map[string]crmlead.ID, error) {
	wanted := make(map[string]bool, len(phones))
	for _, p := range phones {
		wanted[p] = p != ""
	}
	oldest := map[string]*crmlead.CrmLead{}
	for _, l := range r.ByID {
		p := l.Profile().PhoneE164
		if l.TenantID() != tenantID || !wanted[p] {
			continue
		}
		if o, ok := oldest[p]; !ok || l.CreatedAt().Before(o.CreatedAt()) || (l.CreatedAt().Equal(o.CreatedAt()) && l.ID() < o.ID()) {
			oldest[p] = l
		}
	}
	out := make(map[string]crmlead.ID, len(oldest))
	for p, l := range oldest {
		out[p] = l.ID()
	}
	return out, nil
}

// ListPage mirrors the adapter's list: the stages, temperatures and owner (with the
// unassigned pool) filters, sorted (created_at DESC, id DESC) with the
// keyset cursor and the peek-one-extra HasMore. The other filters (city, pincode, name, ...) are
// SQL-only and covered by the adapter integration tests.
func (r *FakeRepository) ListPage(_ context.Context, tenantID tenancy.ID, f crmlead.ListFilter, cursor pagination.Cursor, pageSize int) (pagination.Page[*crmlead.CrmLead], error) {
	return r.listPage(tenantID, f, cursor, pageSize, true)
}

// listPage is [FakeRepository.ListPage] in created order, newest first when desc.
func (r *FakeRepository) listPage(tenantID tenancy.ID, f crmlead.ListFilter, cursor pagination.Cursor, pageSize int, desc bool) (pagination.Page[*crmlead.CrmLead], error) {
	out := make([]*crmlead.CrmLead, 0, len(r.ByID))
	for _, l := range r.ByID {
		if l.TenantID() != tenantID || !matchesFilter(l, f) || (f.BatchID != "" && !r.inBatch(l.ID(), f.BatchID)) {
			continue
		}
		out = append(out, l)
	}
	then := func(a, b *crmlead.CrmLead) int { // a before b in the order asked: negative
		c := a.CreatedAt().Compare(b.CreatedAt())
		if c == 0 {
			c = cmp.Compare(a.ID().String(), b.ID().String())
		}
		if desc {
			return -c
		}
		return c
	}
	slices.SortFunc(out, then)
	if cursor.ID != "" {
		out = slices.DeleteFunc(out, func(l *crmlead.CrmLead) bool { // the cursor's row and everything before it
			c := l.CreatedAt().Compare(cursor.SortValue)
			if c == 0 {
				c = cmp.Compare(l.ID().String(), cursor.ID)
			}
			if desc {
				c = -c
			}
			return c <= 0
		})
	}
	hasMore := false
	if pageSize > 0 && len(out) > pageSize {
		out, hasMore = out[:pageSize], true
	}
	next := ""
	if hasMore {
		last := out[len(out)-1]
		token, err := pagination.Encode(pagination.Cursor{SortValue: last.CreatedAt(), ID: last.ID().String()}, pagination.BindTenant(pagination.ListCrmLeadsBulk, tenantID))
		if err != nil {
			return pagination.Page[*crmlead.CrmLead]{}, err
		}
		next = token
	}
	return pagination.Page[*crmlead.CrmLead]{Items: out, HasMore: hasMore, NextCursor: next}, nil
}

// inBatch mirrors the batch filter: the lead has an assignment of that batch among its emitted events.
func (r *FakeRepository) inBatch(id crmlead.ID, batch string) bool {
	return slices.ContainsFunc(r.EmittedEventsByLead[id], func(e crmlead.Event) bool {
		a, ok := e.(crmlead.AssignedEvent)
		return ok && a.BatchID == batch
	})
}

func matchesFilter(l *crmlead.CrmLead, f crmlead.ListFilter) bool {
	switch {
	case f.Stages != nil && !slices.Contains(f.Stages, l.Stage()):
		return false
	case f.Temperatures != nil && !slices.Contains(f.Temperatures, l.Temperature()):
		return false
	case !f.Owner.Allows(l.AssigneeMembershipID()):
		return false
	}
	return true
}

// keyHeld mirrors uq_crm_leads_source_key: a lead of tenantID carries key.
func (r *FakeRepository) keyHeld(tenantID tenancy.ID, kind bulkimport.Kind, key string) bool {
	for _, l := range r.ByID {
		if o := l.Origin(); o != nil && l.TenantID() == tenantID && l.ImportKind() == kind && o.SourceKey == key {
			return true
		}
	}
	return false
}

// ListIDsBySourceKeys mirrors the adapter: the customers of tenantID carrying one of keys.
func (r *FakeRepository) ListIDsBySourceKeys(_ context.Context, tenantID tenancy.ID, kind bulkimport.Kind, keys []string) (map[string]crmlead.Keyed, error) {
	out := map[string]crmlead.Keyed{}
	for _, k := range keys {
		for _, l := range r.ByID {
			if o := l.Origin(); o != nil && l.TenantID() == tenantID && l.ImportKind() == kind && o.SourceKey == k {
				out[k] = crmlead.Keyed{ID: l.ID(), ImportID: o.ImportID}
			}
		}
	}
	return out, nil
}

// ListIDsByPendingOwners satisfies [crmlead.OwnerWaits]: oldest first (created, then id), at most limit.
func (r *FakeRepository) ListIDsByPendingOwners(_ context.Context, tenantID tenancy.ID, keys crmlead.OwnerKeySet, limit int) ([]crmlead.ID, error) {
	var hits []*crmlead.CrmLead
	for _, l := range r.ByID {
		k := l.PendingOwner()
		if l.TenantID() == tenantID && ((k.Mobile != "" && slices.Contains(keys.Mobiles, k.Mobile)) || (k.Email != "" && slices.Contains(keys.Emails, k.Email))) {
			hits = append(hits, l)
		}
	}
	slices.SortFunc(hits, func(a, b *crmlead.CrmLead) int {
		if c := a.CreatedAt().Compare(b.CreatedAt()); c != 0 {
			return c
		}
		return strings.Compare(a.ID().String(), b.ID().String())
	})
	out := make([]crmlead.ID, 0, len(hits))
	for _, l := range hits {
		if len(out) == limit {
			break
		}
		out = append(out, l.ID())
	}
	return out, nil
}

// ListPendingOwners satisfies [crmlead.OwnerWaits].
func (r *FakeRepository) ListPendingOwners(_ context.Context, tenantID tenancy.ID, ids []crmlead.ID) (map[crmlead.ID]crmlead.OwnerKeys, error) {
	out := map[crmlead.ID]crmlead.OwnerKeys{}
	for _, id := range ids {
		if l, ok := r.ByID[id]; ok && l.TenantID() == tenantID && !l.PendingOwner().IsZero() {
			out[id] = l.PendingOwner()
		}
	}
	return out, nil
}

// UpdateByIDs satisfies [crmlead.OwnerWaits]: each lead of the tenant in id order, like the adapter.
func (r *FakeRepository) UpdateByIDs(ctx context.Context, tenantID tenancy.ID, ids []crmlead.ID, fn func(*crmlead.CrmLead) (bool, error)) error {
	sorted := slices.Clone(ids)
	slices.Sort(sorted)
	for _, id := range slices.Compact(sorted) {
		if l, ok := r.ByID[id]; !ok || l.TenantID() != tenantID {
			continue
		}
		if err := r.UpdateByID(ctx, tenantID, id, fn); err != nil {
			return err
		}
	}
	return nil
}

// GetListed is GetByID with no projections (the fake keeps none).
func (r *FakeRepository) GetListed(ctx context.Context, tenantID tenancy.ID, id crmlead.ID) (crmlead.Listed, error) {
	l, err := r.GetByID(ctx, tenantID, id)
	if err != nil {
		return crmlead.Listed{}, err
	}
	return crmlead.Listed{Lead: l}, nil
}

// ErrSortNotFaked is a sort the fake does not serve; the adapter's integration tests cover the others.
var ErrSortNotFaked = errors.New("crmleadtest: the fake serves created:desc and created:asc only")

// ListSorted serves created:desc and created:asc (only the stages, temperatures and owner filters apply; the
// adapter's integration tests cover the rest); any other sort is [ErrSortNotFaked], never silently another order.
// A next cursor is issued for the sort asked, as the adapter's are.
func (r *FakeRepository) ListSorted(_ context.Context, tenantID tenancy.ID, f crmlead.ListFilter, sort listquery.Sort, cursor pagination.Cursor, pageSize int) (pagination.Page[crmlead.Listed], error) {
	desc := true // no sort named is the default, created:desc
	if sort != (listquery.Sort{}) {
		if k := sort.String(); k != "created:desc" && k != "created:asc" {
			return pagination.Page[crmlead.Listed]{}, fmt.Errorf("%w: %s", ErrSortNotFaked, k)
		}
		desc = sort.Desc()
	}
	page, err := r.listPage(tenantID, f, cursor, pageSize, desc)
	if err != nil {
		return pagination.Page[crmlead.Listed]{}, err
	}
	out := pagination.Page[crmlead.Listed]{Items: make([]crmlead.Listed, len(page.Items)), HasMore: page.HasMore}
	for i, l := range page.Items {
		out.Items[i] = crmlead.Listed{Lead: l}
	}
	if page.HasMore {
		last := page.Items[len(page.Items)-1]
		if out.NextCursor, err = pagination.Encode(pagination.Cursor{Key: sort.String(), SortValue: last.CreatedAt(), ID: last.ID().String()}, pagination.BindTenant(pagination.ListCrmLeads, tenantID)); err != nil {
			return pagination.Page[crmlead.Listed]{}, err
		}
	}
	return out, nil
}

// CountCapped counts the matches the fake's list filters keep, up to limit (one fake page at most).
func (r *FakeRepository) CountCapped(_ context.Context, tenantID tenancy.ID, f crmlead.ListFilter, limit int) (int, error) {
	page, err := r.listPage(tenantID, f, pagination.Cursor{}, limit, true)
	return len(page.Items), err
}

// FilersOf mirrors the adapter: the assignee and creator of each of ids that is a lead of tenantID.
func (r *FakeRepository) FilersOf(_ context.Context, tenantID tenancy.ID, ids []crmlead.ID) (map[crmlead.ID]crmlead.Filer, error) {
	out := map[crmlead.ID]crmlead.Filer{}
	for _, id := range ids {
		if _, err := uuid.Parse(string(id)); err != nil { // as the Postgres reader: an id that is no UUID is a fault
			return nil, fmt.Errorf("crm lead fake: filers of lead id %q: %w", id, err)
		}
		if l, ok := r.ByID[id]; ok && l.TenantID() == tenantID {
			out[id] = crmlead.Filer{Assignee: l.AssigneeMembershipID(), Creator: l.CreatedByMembershipID()}
		}
	}
	return out, nil
}
