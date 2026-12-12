package crmlead

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ----- Sentinel errors ------------------------------------------------------

// ErrNotFound is returned by Repository.GetByID / GetBySourcePurchaseID
// when no lead exists for the supplied identifier (or RLS silently
// hides a cross-tenant row).
var ErrNotFound = errs.New(errs.KindNotFound, "crm_lead", "crm lead not found")

// ErrSourceKeyTaken — another customer of the company already carries the source key an import row came
// under (a second commit of the key raced this one; the import answers it as its 409 conflict).
var ErrSourceKeyTaken = errors.New("crm lead: a customer already carries this source key")

// ----- Repository contract --------------------------------------------------

// Repository persists CrmLead aggregates. The contract is declared here
// in the domain package per Cheney "accept interfaces, return structs" —
// the CONSUMER (the application service) defines what it needs;
// adapters in internal/crm/adapters/ implement.
//
// All methods MUST be safe for concurrent use by multiple goroutines.
//
// Tenant scoping (ADR 0062 — TDL canon): every method that takes an ID
// without an aggregate ALSO takes an EXPLICIT tenantID parameter. The
// adapter binds the GUC from the parameter at tx-begin (NOT from ctx-
// tenancy.WithID — that's a domain value in context, which Khorikov §11
// + Cheney mark as a hidden input). RLS remains the security backstop;
// the explicit param is the API surface contract.
type Repository interface {
	// Add persists a brand-new lead from [New] or [NewFromPurchaseSnapshot].
	// The aggregate already carries its TenantID — no separate param needed.
	// The aggregate's PullEvents are drained inside the same transaction
	// and appended to the crm.outbox table per ADR 0027.
	//
	// Returns nil on success. The subscriber path checks
	// GetBySourcePurchaseID FIRST for idempotency; a same-purchase-id
	// double-Add will surface as a UNIQUE-violation wrapped error.
	Add(ctx context.Context, l *CrmLead) error

	// AddMany persists the customers of one workbook import chunk (all of tenantID, from [NewImported]; [ErrSourceKeyTaken] when a key is on a lead already)
	// in ONE multi-row statement, joining the ambient transaction (the import's chunk transaction)
	// when ctx carries one. A lead with events, an assignee, product ranges or dosage forms is refused
	// (the statement would lose them). A phone the company already holds is
	// [ErrPhoneTaken].
	AddMany(ctx context.Context, tenantID tenant.ID, ls []*CrmLead) error

	// ListIDsBySourceKeys answers, among keys, the customers of tenantID that carry one as the key an import
	// landed them under (design 2026-12-12 §4.2.1: the record is its own claim), each with its id and import.
	ListIDsBySourceKeys(ctx context.Context, tenantID tenant.ID, keys []string) (map[string]Keyed, error)

	// UpdateByID loads the lead (scoped to tenantID), runs updateFn (which
	// mutates state via aggregate methods), then persists + emits events —
	// all in one transaction. TDL Sep 2024 canon.
	//
	// updateFn returns (true, nil) to commit; (false, nil) to abort
	// without changes; (_, err) to roll back.
	//
	// Returns [ErrNotFound] when the lead doesn't exist in the tenant
	// (or RLS hides it).
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, updateFn func(*CrmLead) (bool, error)) error

	// GetByID returns the lead from the supplied tenant or [ErrNotFound].
	// Read-only path; does not drain events or open a write transaction.
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*CrmLead, error)

	// GetBySourcePurchaseID returns the lead minted from the given
	// Platform purchase event under the supplied tenant scope, or
	// [ErrNotFound] when no such lead exists. The subscriber's
	// idempotency check uses this.
	GetBySourcePurchaseID(ctx context.Context, tenantID tenant.ID, purchaseID string) (*CrmLead, error)

	// ListPage is the cursor-paginated list endpoint per ADR 0038.
	// Sort tuple is (created_at DESC, id DESC). filter narrows the
	// returned set; all filter fields are optional (empty/zero means
	// no filter). The returned [pagination.Page] carries HasMore +
	// NextCursor for the next-page request.
	ListPage(ctx context.Context, tenantID tenant.ID, filter ListFilter, cursor pagination.Cursor, pageSize int) (pagination.Page[*CrmLead], error)
}

// Keyed is a customer named by its source key: its id and the import that landed it (what ADR 0081 rule 2
// tells a repeat inside one workbook from a key an earlier import landed by).
type Keyed struct {
	ID       ID
	ImportID uuid.UUID
}

// PhoneHolder is the lead that already holds a phone: its id and who it is assigned to ("" when it
// sits in the pool), which is what a caller's scope needs to decide whether the id may be shown.
type PhoneHolder struct {
	LeadID               ID
	AssigneeMembershipID string
}

// PhoneFinder answers "does a lead of the company already hold this phone" (LB-3 / LB-4). It is
// apart from [Repository] because only the create and edit commands ask it.
type PhoneFinder interface {
	// FindByPhone returns the oldest lead of tenantID holding phone other than except (the lead being
	// edited; "" when creating), or [ErrNotFound] when no lead holds it.
	FindByPhone(ctx context.Context, tenantID tenant.ID, phone string, except ID) (PhoneHolder, error)
	// ListByPhones answers, for each of phones a lead of tenantID holds, the oldest such lead: every lead,
	// purchased ones included (a workbook import never lands a second lead on a phone). A phone nobody
	// holds, and "", are absent from the map.
	ListByPhones(ctx context.Context, tenantID tenant.ID, phones []string) (map[string]ID, error)
}

// ListFilter narrows the lead-list result set per BRD §6.3. All fields
// are optional (zero value disables the filter). Multi-select fields
// (ProductRanges, DosageForms) use AND semantics — the lead must contain
// ALL listed values, matching GIN @> behaviour.
type ListFilter struct {
	Stage                Stage
	Stages               []Stage // any of these stages (ANDed with Stage); nil = no narrowing
	Temperature          Temperature
	AssigneeMembershipID string // zero string means no filter (use OnlyAssignedToMe via SelfFilter)
	City                 string
	Pincode              string
	BusinessType         string
	MedicineSystem       string
	ProductRanges        []string
	DosageForms          []string
	NameQuery            string // pg_trgm partial-match search on contact_name

	// UnassignedOnly narrows to leads with no assignee (LB-1, the pool). The app layer applies it
	// only inside a scope that sees the pool; the list never widens a scope.
	UnassignedOnly bool
	// Source narrows to purchased, hand-entered (LB-2) or imported leads ("" = all).
	Source Source

	// Missing narrows to the customers (converted leads, preflight M13) that miss this field, one of
	// [GapFields]; "" = no narrowing.
	Missing string

	// BatchID narrows to the leads one handover or one bulk call moved: the batch id its assignment-
	// history rows share ("the book X left", ADR 0077). It never combines with UnassignedOnly (the
	// port refuses it); "" = no narrowing.
	BatchID string

	// SelfFilter constrains the result set to these assignees (ANDed with
	// AssigneeMembershipID). Used by the app layer to enforce the caller's lead
	// scope (ADR 0075): themselves, or themselves plus their team, for callers
	// without [crm.leads.read_all]. nil = unrestricted.
	SelfFilter []string

	// AssigneeIn narrows to leads assigned to one of these members (ANDed with
	// the rest): the handover queue passes the company's members who have left. nil
	// = no narrowing; an empty non-nil list matches nothing.
	AssigneeIn []string
}

// UnassignedPool is the entry of an assignee list (ListFilter.SelfFilter, a
// command's OnlyAssignedTo) that stands for leads with no assignee yet
// (ADR 0076 V5). A real assignee is always a membership UUID, never "".
const UnassignedPool = ""

// Compile-time guarantee that the sentinel errors are wrapped-comparable.
var _ = errors.Is
