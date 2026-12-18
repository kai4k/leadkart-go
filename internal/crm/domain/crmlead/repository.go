package crmlead

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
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

// ErrNameSearchTooBroad — a name search under a sort other than the name sorts starts more of the caller's leads than a read
// can order ([MaxNameSearch]): the caller types more of the name. The name sorts walk the name index in order and have no cap.
var ErrNameSearchTooBroad = errors.New("crm lead: the name search starts too many leads")

// MaxNameSearch is the most leads a name search under another sort may name: they are read through the name index, in name
// order and under that limit, and ordered by the sort in the adapter.
const MaxNameSearch = 500

// MaxCityFilter is the most cities one list asks for: each is read through its own index range, in the sort's order, and the reads are merged
// (a statement over several cities would Sort every lead of them). More is `too_many_values`.
const MaxCityFilter = 10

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

	// ListIDsBySourceKeys answers, among keys, the records of import kind kind (customers or leads: one key space
	// each) of tenantID that carry one as the key an import landed them under (design 2026-12-12 §4.2.1: the record
	// is its own claim), each with its id and import.
	ListIDsBySourceKeys(ctx context.Context, tenantID tenant.ID, kind bulkimport.Kind, keys []string) (map[string]Keyed, error)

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

// TimeRange is a half-open range of instants [From, To); nil is an open end. The query handler builds it
// from a civil date range on the company's business-day offset.
type TimeRange struct{ From, To *time.Time }

// OwnerFilter narrows to the leads of some assignees. Restricted false is no narrowing; otherwise the
// leads assigned to one of Members, plus the unassigned pool when Pool. Restricted with no members and
// no pool matches nothing. Built from the caller's scope and its owner filter (leadscope.Scope.Narrow).
type OwnerFilter struct {
	Restricted bool
	Members    []string
	Pool       bool
}

// OwnerFilterOf reads an assignee list as the commands carry it (nil = unrestricted; [UnassignedPool]
// among the entries stands for the pool) as an [OwnerFilter].
func OwnerFilterOf(assignees []string) OwnerFilter {
	if assignees == nil {
		return OwnerFilter{}
	}
	out := OwnerFilter{Restricted: true, Members: []string{}}
	for _, a := range assignees {
		if a == UnassignedPool {
			out.Pool = true
			continue
		}
		out.Members = append(out.Members, a)
	}
	return out
}

// Intersect narrows o by other: a lead must satisfy both.
func (o OwnerFilter) Intersect(other OwnerFilter) OwnerFilter {
	switch {
	case !o.Restricted:
		return other
	case !other.Restricted:
		return o
	}
	out := OwnerFilter{Restricted: true, Members: []string{}, Pool: o.Pool && other.Pool}
	for _, m := range o.Members {
		if slices.Contains(other.Members, m) {
			out.Members = append(out.Members, m)
		}
	}
	return out
}

// ListFilter narrows the lead-list result set per BRD §6.3 and the W3 lists plan. All fields are optional
// (zero value disables the filter). A multi-value filter matches any of its values, except the multi-select
// profile fields (ProductRanges, DosageForms), which use AND semantics: the lead must contain ALL listed
// values, as the GIN @> operator does.
type ListFilter struct {
	Stages          []Stage
	Temperatures    []Temperature
	Sources         []Source
	Cities          []string // matched case- and space-insensitively (city_key)
	Districts       []string
	States          []string // GST state codes
	Pincodes        []string
	BusinessTypes   []string
	MedicineSystems []string
	ProductRanges   []string
	DosageForms     []string
	NameQuery       string // partial-match search on contact_name

	Created, Converted, LastContacted TimeRange
	// NotContactedSince narrows to leads never contacted, or last contacted before it.
	NotContactedSince *time.Time
	// FollowUp narrows to leads whose next follow-up falls in the range; NoFollowUp to leads with none
	// pending. Both ask different questions: they are not combined by the port.
	FollowUp   TimeRange
	NoFollowUp bool

	HasPhone, HasGST, HasDrugLicence bool

	// PhoneExact is the 10 national digits of a phone search, PhonePrefix their leading 4 to 9; GSTIN the
	// exact upper-cased GSTIN. The port refuses them with each other and with NameQuery.
	PhoneExact, PhonePrefix, GSTIN string

	// Owner narrows to the leads of these assignees: the caller's lead scope (ADR 0075) intersected with
	// the owner and team filters, or a command's from-assignee.
	Owner OwnerFilter

	// Missing narrows to the customers (converted leads, preflight M13) that miss this field, one of
	// [GapFields]; "" = no narrowing.
	Missing string

	// BatchID narrows to the leads one handover or one bulk call moved: the batch id its assignment-
	// history rows share ("the book X left", ADR 0077). It never combines with the pool (the port refuses
	// it); "" = no narrowing.
	BatchID string
}

// UnassignedPool is the entry of an assignee list (ListFilter.SelfFilter, a
// command's OnlyAssignedTo) that stands for leads with no assignee yet
// (ADR 0076 V5). A real assignee is always a membership UUID, never "".
const UnassignedPool = ""

// Compile-time guarantee that the sentinel errors are wrapped-comparable.
var _ = errors.Is

// Listed is a lead as the Leads list reads it: the aggregate and the two projections its sorts use
// (migration 20261221010002). The aggregate never holds the projections; a zero time means none (never
// contacted, no pending follow-up).
type Listed struct {
	Lead            *CrmLead
	LastContactedAt time.Time
	NextFollowUpAt  time.Time
}

// Allows reports whether a lead assigned to assignee ("" = the pool) passes the filter.
func (o OwnerFilter) Allows(assignee string) bool {
	if !o.Restricted {
		return true
	}
	if assignee == UnassignedPool {
		return o.Pool
	}
	return slices.Contains(o.Members, assignee)
}

// CityKey is the key a city is filtered by: the stored `city_key` (lower case, trimmed), so "Pune", "pune" and " PUNE " are one city.
func CityKey(city string) string { return strings.ToLower(strings.TrimSpace(city)) }

// CityKeys is the distinct keys of cities, in the order first asked: a city asked twice in other spellings is read once, and
// [MaxCityFilter] counts keys.
func CityKeys(cities []string) []string {
	out := make([]string, 0, len(cities))
	for _, c := range cities {
		if k := CityKey(c); !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out
}

// Filer is who a lead's records are filed under when nobody else is named: the member it is assigned to now and
// the one who created it ("" for none, a lead nobody owns or one a LeadKart staff import landed).
type Filer struct {
	Assignee string
	Creator  string
}

// FilerFinder answers "who is each of these leads filed under" for the follow-ups import: one read for a chunk. It
// is apart from [Repository] because only that import asks it.
type FilerFinder interface {
	// FilersOf answers, for each of ids that is a lead of tenantID, its [Filer]; an id that is no lead of the
	// company is absent from the map.
	FilersOf(ctx context.Context, tenantID tenant.ID, ids []ID) (map[ID]Filer, error)
}
