// Package crmlead defines the CrmLead aggregate — the tenant-side
// lead-profile + lifecycle owner for the CRM module per ADR 0060.
//
// Per BRD §6.3 + the Identity model in `multi-tenancy.md`: CrmLead is
// tenant-scoped (every row carries a tenant_id; RLS+FORCE on the table).
// Construction is via [New] (factory enforcing invariants) for fresh
// leads, [NewFromPurchaseSnapshot] for the lead-purchased subscriber
// path, or [UnmarshalFromDB] for repository re-hydration.
//
// State machine: [Stage] forward + [Temperature] axis are INDEPENDENT.
// Aggregate methods emit one domain event per transition; the repository
// drains them via [PullEvents] when persisting.
package crmlead

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/gststate"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
)

// validateUUIDString returns ErrInvalid wrapping a clear message when
// `val` is not a RFC 9562 UUID. Empty input is REJECTED (caller is
// responsible for "optional field" handling — pass the empty-string
// through validateOptionalUUID instead).
//
// Per ADR 0060 + reviewer finding H6: every domain ID stored on a
// CrmLead must parse as a UUID at AGGREGATE-CONSTRUCTION time, not
// later at the outbox boundary. This prevents the previous footgun
// where mustParseUUID(...) panicked from the request path on a
// malformed ID that snuck past command validation.
func validateUUIDString(name, val string) error {
	if val == "" {
		return fmt.Errorf("%w: %s required", ErrInvalid, name)
	}
	if _, err := uuid.Parse(val); err != nil {
		return fmt.Errorf("%w: %s not a valid uuid", ErrInvalid, name)
	}
	return nil
}

// MovedBy is who moved a record (ADR 0077): a member of the company, or platform staff acting for it
// (the operator's person, Member empty), exactly one. The CRM's three moves (a lead, a reminder, an
// assignment-history row) take it from [NewMovedBy], the one check they share (LVR-M7); Tasks keeps its
// own at the module boundary.
type MovedBy struct {
	Member   string
	Operator string
}

// NewMovedBy trims both ids and refuses anything but exactly one UUID ([ErrInvalid]).
func NewMovedBy(member, operator string) (MovedBy, error) {
	member, operator = strings.TrimSpace(member), strings.TrimSpace(operator)
	if err := validateExactlyOneActor(member, operator); err != nil {
		return MovedBy{}, err
	}
	return MovedBy{Member: member, Operator: operator}, nil
}

// validateExactlyOneActor checks who made a move (ADR 0077): a member of the company, or platform staff
// acting for it (the operator's person), exactly one and a UUID.
func validateExactlyOneActor(member, operator string) error {
	if (member == "") == (operator == "") {
		return fmt.Errorf("%w: assigned-by: exactly one of a membership id or an operator person id", ErrInvalid)
	}
	if member != "" {
		return validateUUIDString("assigned-by membership id", member)
	}
	return validateUUIDString("assigned-by operator person id", operator)
}

// validateOptionalUUID is the empty-allowed variant. Returns nil if
// val is empty; otherwise validates per validateUUIDString.
func validateOptionalUUID(name, val string) error {
	if val == "" {
		return nil
	}
	return validateUUIDString(name, val)
}

// ErrInvalid is the sentinel returned (wrapped via %w) by [New] +
// transition methods on invariant violation. Callers branch via
// [errors.Is] in error-mapping middleware.
var ErrInvalid = errs.New(errs.KindInvalidInput, "crm_lead", "invalid crm lead")

// ErrTerminal is returned by [ChangeStage] / [ChangeTemperature] /
// [Convert] / [Lose] / [Assign] / [Reassign] when the lead is in a
// terminal stage ([StageConverted] / [StageLost]). Caller maps to 409
// Conflict.
var ErrTerminal = errs.New(errs.KindConflict, "crm_lead", "lead is in a terminal stage")

// ErrNotLost is returned by [CrmLead.Reopen] for a lead that is not lost.
var ErrNotLost = errs.New(errs.KindConflict, "crm_lead", "lead is not lost")

// ID is the lead primary key — UUIDv7 string for B-tree locality.
type ID string

// IsZero reports whether ID is unset.
func (i ID) IsZero() bool { return i == "" }

// String returns the underlying UUID string.
func (i ID) String() string { return string(i) }

// Field length caps. Mirror the CHECK constraints in migration
// 20260602000001 so domain validation matches DB validation.
const (
	contactNameMin = 1
	contactNameMax = 200
	lostReasonMax  = 1000
	// LostReasonMaxChars is the most characters of a lost reason an import keeps (the byte bound is 1000, 4 bytes a character at most).
	LostReasonMaxChars = 250
	mobileE164Regex    = `^\+91[0-9]{10}$` // matches BRD §5 phone-format
	pincodeRegex       = `^[1-9][0-9]{5}$` // canon: India-Post, first digit 1-9 (rejects 000000)
)

// pincodePattern is the compiled India-Post pincode rule (BRD §A-B.1),
// replicated from common/refdata/pincode — see validateProfile for why
// the canonical VO can't be imported into this domain package.
var pincodePattern = regexp.MustCompile(pincodeRegex)

// Profile bundles the BRD §6.3 indexed columns + JSONB supplementary
// fields. Treated as a single VO at the aggregate boundary; the
// repository decomposes it into the per-column persistence shape.
//
// All filterable columns live as direct fields, and so do the customer-profile columns a workbook
// import brings (GSTIN, address lines, drug licence numbers, contact person: Ruling 11); the other
// supplementary data (PAN / email / notes) lives in [Extra]. The DB schema enforces the same split via
// dedicated columns + a single jsonb `extra_profile` column.
//
// Empty-string defaults match the migration's NOT NULL DEFAULT ” shape —
// the aggregate accepts partial profiles (manual import slice 2+ will use
// this).
type Profile struct {
	ContactName string
	PhoneE164   string
	City        string
	District    string
	// StateCode is the customer's state as a GST state code, one of common/gststate.Current ("27"
	// for Maharashtra); "" when not recorded. The sales documents take their place of supply from it,
	// so it is a picked code, never typed text (GOR-I1).
	StateCode      string
	Pincode        string
	BusinessType   BusinessType   // "" | "PCD" | "ThirdParty"
	MedicineSystem MedicineSystem // "" | "Allopathic" | "Ayurvedic"
	OrderValue     OrderValue     // "" | "Below5000" | "Upto25000" | "Upto50000" | "Above50000"
	BuyTimeline    BuyTimeline    // "" | "WithinWeek" | "Within15Days" | "WithinMonth"
	HasDrugLicence bool
	HasGst         bool
	GstVerified    bool
	ProductRanges  []string
	DosageForms    []string

	// GSTIN is the customer's GSTIN (common/gst: 15 characters, upper case); "" when not recorded.
	GSTIN string
	// AddressLine1 and AddressLine2 are the customer's postal address; AddressLine1 "" = no address
	// (a dispatch needs one).
	AddressLine1, AddressLine2 string
	// DrugLicenceNumbers is the customer's drug licence numbers as one text ("20B-123, 21B-124").
	DrugLicenceNumbers string
	// ContactPerson is the person to speak to; ContactName is the customer's (the lead's) name.
	ContactPerson string

	// Channel is how the lead reached the company ("" = not recorded); Campaign is a free label.
	Channel, Campaign string

	// Tags are lower-case labels the company sorts its leads by; CustomFields are the values of the fields the company defined
	// (leadsettings), keyed by field id.
	Tags         []string
	CustomFields map[string]string

	Extra ExtraProfile // non-filterable supplementary fields (DB JSONB)
}

// ExtraProfile is the JSONB-backed supplementary-data carrier. Per BRD
// §6.3 + database.md "JSONB rule": never used in WHERE clauses.
type ExtraProfile struct {
	PanNumber string `json:"pan_number,omitzero"`
	HasPan    bool   `json:"has_pan,omitzero"`
	Email     string `json:"email,omitzero"`
	Notes     string `json:"notes,omitzero"`
}

// CrmLead is the aggregate root.
//
// Invariants (enforced by [New] + state-transition methods):
//   - ID + TenantID non-zero; ContactName + PhoneE164 non-empty.
//   - Stage + Temperature are valid catalogue entries.
//   - Stage transitions follow the strict state machine + are blocked
//     once a terminal stage is reached.
//   - Convert / Lose are idempotent ONLY on self-transition (same actor +
//     same reason for Lose); otherwise rejected.
type CrmLead struct {
	id          ID
	tenantID    tenancy.ID // owning tenant (typed alias prevents accidental ID swap)
	profile     Profile
	stage       Stage
	temperature Temperature

	// Source provenance — set for leads created via the lead-purchased
	// subscriber. Manual-import paths (slice 2+) leave these zero.
	sourcePurchaseID     string // platform.lead-purchased.v1 PurchaseID; UNIQUE on the table
	sourcePlatformLeadID string // platform_leads.id
	// purchaseLinks are the purchases attached since the lead was loaded ([CrmLead.AttachPurchase]), drained by the repository.
	purchaseLinks []PurchaseLink
	// origin is the import and the row key a workbook import landed the lead under (a customer, [NewImported]); nil
	// for a lead entered by hand or bought.
	origin *bulkimport.Origin
	// importKind is the import kind that landed the lead (customers or leads): its key space. Written at the first insert;
	// empty on a lead read back from the table, which never writes it again.
	importKind bulkimport.Kind

	// Current assignee (mirrored from the latest crm.assignment_history row).
	// Cleared (zero) when the lead has never been assigned.
	assigneeMembershipID string
	assignedAt           time.Time
	// assignmentVersion is the per-lead fencing token: it advances by one on every real
	// reassignment, under the lead's row lock, so consumers order assignments by it rather than by
	// any server's clock (review G4 final M-6).
	assignmentVersion int64
	// pendingOwner is the owner an imported customer nobody owns waits for (lane OW); zero otherwise.
	pendingOwner OwnerKeys
	// pendingNote and pendingFollowUpAt are an imported lead's next step until its import event is taken in ([NewImportedLead]).
	pendingNote       string
	pendingFollowUpAt time.Time

	// Lifecycle metadata.
	convertedAt             time.Time
	convertedByMembershipID string
	lostAt                  time.Time
	lostByMembershipID      string
	lostReason              string
	lostReasonCode          LostReasonCode

	mergedInto                 ID
	mergedAt                   time.Time
	convertedFrom              Stage
	conversionUndoRequestedAt  time.Time
	conversionUndoFailedReason string

	createdAt             time.Time
	createdByMembershipID string // empty for subscriber-created leads and for LeadKart staff imports
	// operatorPersonID is the LeadKart staff person who imported the lead inside operator scope (ADR
	// 0080, preflight H1); uuid.Nil otherwise.
	operatorPersonID uuid.UUID

	// Last hand edit of the contact / profile (LB-4); zero / empty when never edited.
	profileUpdatedAt             time.Time
	profileUpdatedByMembershipID string

	events []Event
}

// New constructs a brand-new manually-entered CrmLead in [StageNew] +
// [TemperatureWarm]. Used by the (slice 2+) manual-import path; the
// subscriber path uses [NewFromPurchaseSnapshot] instead.
//
// On success, the lead has recorded a [Registered] event which the repository
// drains via [PullEvents] when persisting.
//
// `now` is the injected wall-clock (Pure Domain canon — ADR 0047).
func New(id ID, tenantID tenancy.ID, p Profile, createdByMembershipID string, now time.Time) (*CrmLead, error) {
	l, err := build(id, tenantID, p, createdByMembershipID, now)
	if err != nil {
		return nil, err
	}
	l.record(Registered{LeadID: id, TenantID: tenantID, Source: RegisteredManual, Stage: l.stage, At: now})
	return l, nil
}

// build is the construction [New] and [NewManual] share: the validated lead, before it records that it was registered.
func build(id ID, tenantID tenancy.ID, p Profile, createdByMembershipID string, now time.Time) (*CrmLead, error) {
	if id.IsZero() {
		return nil, fmt.Errorf("%w: id required", ErrInvalid)
	}
	if err := validateUUIDString("id", id.String()); err != nil {
		return nil, err
	}
	if err := validateUUIDString("tenant id", strings.TrimSpace(tenantID.String())); err != nil {
		return nil, err
	}
	if err := validateOptionalUUID("created by membership id", createdByMembershipID); err != nil {
		return nil, err
	}
	p = p.trimmed()
	if err := validateProfile(p, phoneRequired); err != nil {
		return nil, err
	}
	if now.IsZero() {
		return nil, fmt.Errorf("%w: now required", ErrInvalid)
	}
	l := &CrmLead{
		id:                    id,
		tenantID:              tenantID,
		profile:               p,
		stage:                 StageNew,
		temperature:           TemperatureWarm, // sensible default; product UX can override via ChangeTemperature
		createdAt:             now,
		createdByMembershipID: createdByMembershipID,
	}
	return l, nil
}

// PurchaseSnapshot is the subscriber-side adapter for the Platform-emitted
// `platform.lead-purchased.v1` payload. Keeping it as a distinct type
// (vs reusing Profile) lets the subscriber pass through fields the
// aggregate ignores at slice 1 (e.g. AmountPaisa) without forcing
// the domain to know about pricing.
type PurchaseSnapshot struct {
	PurchaseID              string
	PlatformLeadID          string
	PurchasedByMembershipID string
	// AssignTo is the member the buyer named to receive the lead; empty leaves it unassigned, in the company's pool. The caller
	// has judged the member still with the company (ADR 0076 W5).
	AssignTo string

	// All BRD §5 lead form fields — wire-stable strings matching the
	// platform.lead-purchased.v1 contract.
	ContactName    string
	MobileE164     string
	Email          string
	PinCode        string
	City           string
	District       string
	State          string
	Street         string
	HasDrugLicence bool
	HasGst         bool
	GstNumber      string
	HasPan         bool
	PanNumber      string
	BusinessType   string
	MedicineSystem string
	ProductRanges  []string
	DosageForms    []string
	OrderValue     string
	BuyTimeline    string
}

// NewFromPurchaseSnapshot is the subscriber-side factory. Used by the
// `platform.lead-purchased.v1` consumer when no existing CrmLead carries
// this PurchaseID (idempotency check via [Repository.GetBySourcePurchaseID]
// happens FIRST in the subscriber per ADR 0060).
//
// Initial state: [StageNew] + [TemperatureWarm]. Profile populated from
// the snapshot; provenance fields set; assignee left zero (auto-assign
// is a slice 2+ concern).
//
// `now` is the injected wall-clock (Pure Domain canon — ADR 0047).
func NewFromPurchaseSnapshot(id ID, tenantID tenancy.ID, s PurchaseSnapshot, now time.Time) (*CrmLead, error) {
	if id.IsZero() {
		return nil, fmt.Errorf("%w: id required", ErrInvalid)
	}
	if err := validateUUIDString("id", id.String()); err != nil {
		return nil, err
	}
	if err := validateUUIDString("tenant id", strings.TrimSpace(tenantID.String())); err != nil {
		return nil, err
	}
	if err := validateUUIDString("snapshot purchase id", strings.TrimSpace(s.PurchaseID)); err != nil {
		return nil, err
	}
	if err := validateOptionalUUID("snapshot purchased by membership id", s.PurchasedByMembershipID); err != nil {
		return nil, err
	}
	// Parse the wire-string taxonomy fields into the typed enums at the
	// snapshot boundary (TDL Safer Enums). This is where the off-catalogue
	// rejection happens by construction — including OrderValue + BuyTimeline,
	// which the prior bare-string Profile only validated for BusinessType +
	// MedicineSystem. An invalid value fails the factory, never persisting.
	bizType, err := ParseBusinessType(s.BusinessType)
	if err != nil {
		return nil, err
	}
	medSystem, err := ParseMedicineSystem(s.MedicineSystem)
	if err != nil {
		return nil, err
	}
	ordValue, err := ParseOrderValue(s.OrderValue)
	if err != nil {
		return nil, err
	}
	buyTL, err := ParseBuyTimeline(s.BuyTimeline)
	if err != nil {
		return nil, err
	}
	p := Profile{
		ContactName:    s.ContactName,
		PhoneE164:      s.MobileE164,
		City:           s.City,
		District:       s.District,
		StateCode:      stateCodeOf(s.State),
		Pincode:        s.PinCode,
		BusinessType:   bizType,
		MedicineSystem: medSystem,
		OrderValue:     ordValue,
		BuyTimeline:    buyTL,
		HasDrugLicence: s.HasDrugLicence,
		HasGst:         s.HasGst,
		ProductRanges:  s.ProductRanges,
		DosageForms:    s.DosageForms,
		AddressLine1:   strings.TrimSpace(s.Street),
		GSTIN:          snapshotGSTIN(s.GstNumber),
		Extra: ExtraProfile{
			PanNumber: s.PanNumber,
			HasPan:    s.HasPan,
			Email:     s.Email,
		},
	}
	if err := validateProfile(p, phoneRequired); err != nil {
		return nil, err
	}
	if err := validateOptionalUUID("snapshot assignee membership id", s.AssignTo); err != nil {
		return nil, err
	}
	if now.IsZero() {
		return nil, fmt.Errorf("%w: now required", ErrInvalid)
	}
	l := &CrmLead{
		id:                    id,
		tenantID:              tenantID,
		profile:               p,
		stage:                 StageNew,
		temperature:           TemperatureWarm,
		sourcePurchaseID:      s.PurchaseID,
		sourcePlatformLeadID:  s.PlatformLeadID,
		createdAt:             now,
		createdByMembershipID: s.PurchasedByMembershipID,
	}
	l.record(Registered{LeadID: id, TenantID: tenantID, Source: RegisteredPurchased, Stage: l.stage, Assignee: s.AssignTo, PurchaseID: s.PurchaseID, At: now})
	if s.AssignTo != "" {
		// the buyer handed it over at checkout: the registration names the owner and the assignment follows, by the buyer
		if err := l.assign(s.AssignTo, s.PurchasedByMembershipID, "", "", "", false, now); err != nil {
			return nil, err
		}
	}
	return l, nil
}

// Snapshot is the persistence-layer DTO consumed by [UnmarshalFromDB].
// Adapter code scans DB rows into this struct, then re-hydrates via
// [UnmarshalFromDB] — keeps the adapter free of internal field knowledge.
type Snapshot struct {
	ID                      ID
	TenantID                tenancy.ID
	Profile                 Profile
	Stage                   Stage
	Temperature             Temperature
	SourcePurchaseID        string
	SourcePlatformLeadID    string
	AssigneeMembershipID    string
	AssignedAt              time.Time
	AssignmentVersion       int64
	ConvertedAt             time.Time
	ConvertedByMembershipID string
	LostAt                  time.Time
	LostByMembershipID      string
	LostReason              string
	LostReasonCode          LostReasonCode

	MergedInto                 ID
	MergedAt                   time.Time
	ConvertedFrom              Stage
	ConversionUndoRequestedAt  time.Time
	ConversionUndoFailedReason string
	CreatedAt                  time.Time
	CreatedByMembershipID      string
	Origin                     *bulkimport.Origin
	OperatorPersonID           uuid.UUID
	PendingOwner               OwnerKeys

	ProfileUpdatedAt             time.Time
	ProfileUpdatedByMembershipID string
}

// UnmarshalFromDB re-hydrates a CrmLead from persistence. Used ONLY by
// the repository on read paths — does NOT re-validate invariants per
// TDL canon (Wild Workouts Nov 2025).
func UnmarshalFromDB(s Snapshot) *CrmLead {
	return &CrmLead{
		id:                      s.ID,
		tenantID:                s.TenantID,
		profile:                 s.Profile,
		stage:                   s.Stage,
		temperature:             s.Temperature,
		sourcePurchaseID:        s.SourcePurchaseID,
		sourcePlatformLeadID:    s.SourcePlatformLeadID,
		assigneeMembershipID:    s.AssigneeMembershipID,
		assignedAt:              s.AssignedAt,
		assignmentVersion:       s.AssignmentVersion,
		convertedAt:             s.ConvertedAt,
		convertedByMembershipID: s.ConvertedByMembershipID,
		lostAt:                  s.LostAt,
		lostByMembershipID:      s.LostByMembershipID,
		lostReason:              s.LostReason,
		lostReasonCode:          s.LostReasonCode,

		mergedInto:                 s.MergedInto,
		mergedAt:                   s.MergedAt,
		convertedFrom:              s.ConvertedFrom,
		conversionUndoRequestedAt:  s.ConversionUndoRequestedAt,
		conversionUndoFailedReason: s.ConversionUndoFailedReason,
		createdAt:                  s.CreatedAt,
		createdByMembershipID:      s.CreatedByMembershipID,
		origin:                     s.Origin,
		operatorPersonID:           s.OperatorPersonID,
		pendingOwner:               s.PendingOwner,

		profileUpdatedAt:             s.ProfileUpdatedAt,
		profileUpdatedByMembershipID: s.ProfileUpdatedByMembershipID,
	}
}

// ----- Getters --------------------------------------------------------------

// ID returns the lead primary key.
func (l *CrmLead) ID() ID { return l.id }

// TenantID returns the owning tenant ID.
func (l *CrmLead) TenantID() tenancy.ID { return l.tenantID }

// Profile returns the lead's BRD §6.3 profile snapshot.
func (l *CrmLead) Profile() Profile { return l.profile }

// Stage returns the current stage in the lifecycle.
func (l *CrmLead) Stage() Stage { return l.stage }

// Temperature returns the current qualitative interest signal.
func (l *CrmLead) Temperature() Temperature { return l.temperature }

// SourcePurchaseID returns the Platform purchase-event ID that minted
// this lead, or empty for manual-import leads.
func (l *CrmLead) SourcePurchaseID() string { return l.sourcePurchaseID }

// SourcePlatformLeadID returns the originating platform_leads.id, or
// empty for manual-import leads.
func (l *CrmLead) SourcePlatformLeadID() string { return l.sourcePlatformLeadID }

// AssigneeMembershipID returns the current assignee, or empty when the
// lead has never been assigned.
func (l *CrmLead) AssigneeMembershipID() string { return l.assigneeMembershipID }

// AssignedAt returns the timestamp of the most recent assignment;
// zero when never assigned.
func (l *CrmLead) AssignedAt() time.Time { return l.assignedAt }

// AssignmentVersion is the per-lead fencing token: how many real assignments the lead has had.
func (l *CrmLead) AssignmentVersion() int64 { return l.assignmentVersion }

// ConvertedAt returns the terminal-Convert timestamp; zero when the
// lead is not in [StageConverted].
func (l *CrmLead) ConvertedAt() time.Time { return l.convertedAt }

// ConvertedByMembershipID returns the actor who closed the lead via
// Convert; empty when not in [StageConverted].
func (l *CrmLead) ConvertedByMembershipID() string { return l.convertedByMembershipID }

// LostAt returns the terminal-Lose timestamp; zero when the lead is
// not in [StageLost].
func (l *CrmLead) LostAt() time.Time { return l.lostAt }

// LostByMembershipID returns the actor who closed the lead via Lose.
func (l *CrmLead) LostByMembershipID() string { return l.lostByMembershipID }

// LostReason returns the audit reason supplied with Lose.
func (l *CrmLead) LostReason() string { return l.lostReason }

// LostReasonCode returns why a lost lead was lost; "" for a lead that is not lost.
func (l *CrmLead) LostReasonCode() LostReasonCode { return l.lostReasonCode }

// CreatedAt returns the creation timestamp.
func (l *CrmLead) CreatedAt() time.Time { return l.createdAt }

// CreatedByMembershipID returns the actor who created the lead (manual
// import) or the purchaser membership (subscriber path). Empty for
// system-only paths.
func (l *CrmLead) CreatedByMembershipID() string { return l.createdByMembershipID }

// ----- State transitions ----------------------------------------------------

// Assign sets the current assignee. Used for both the FIRST assignment
// (when [AssigneeMembershipID] is zero) and explicit reassignment.
//
// Caller is the manager / admin issuing the change; the lead aggregate
// is the source of truth for the CURRENT assignee, while
// crm.assignment_history records the full audit trail (the App-layer
// command creates BOTH in one UoW — the aggregate emits the event, the
// command writes the history row).
//
// Idempotent: assigning the same member twice no-ops + returns nil.
// Allowed in every stage (ADR 0076 W6): a converted lead is a customer and a lost lead is
// still someone's record, so both can change hands. Stage and temperature changes on a
// terminal lead stay refused.
//
// `reason` is optional — empty is allowed for the first assignment;
// reassignments SHOULD carry one for audit (the App layer can enforce).
//
// `now` is the injected wall-clock (Pure Domain canon — ADR 0047).
func (l *CrmLead) Assign(newAssignee, assignedBy, reason string, now time.Time) error {
	return l.AssignInBatch(newAssignee, assignedBy, reason, "", now)
}

// AssignInBatch is [CrmLead.Assign] for a move made by a bulk call: batchID (the call's id; a
// leaver's handover id for a handover) rides the lead-assigned event, so a consumer can tell one
// bulk move from a thousand single ones (one digest per batch, never one notice per lead).
func (l *CrmLead) AssignInBatch(newAssignee, assignedBy, reason, batchID string, now time.Time) error {
	return l.AssignInBatchAs(newAssignee, assignedBy, "", reason, batchID, now)
}

// AssignInBatchAs is [CrmLead.AssignInBatch] for a move made by a member of the company (assignedBy) or
// by platform staff acting for it (actOperatorID, the operator's person, assignedBy empty): exactly one.
// A handover started by staff is stamped with the operator, never with the leaver (ADR 0077).
func (l *CrmLead) AssignInBatchAs(newAssignee, assignedBy, actOperatorID, reason, batchID string, now time.Time) error {
	return l.assign(newAssignee, assignedBy, actOperatorID, reason, batchID, false, now)
}

// HandOverAs is [CrmLead.AssignInBatchAs] for a move made by a leaver's hand-over (ADR 0077): the batch
// is the hand-over id, and the event says so, so the receiver is told once, with counts, by the
// hand-over's own digest instead of the plain batch notice of an ordinary bulk call (LVR-M9).
func (l *CrmLead) HandOverAs(newAssignee, assignedBy, actOperatorID, reason, handoverID string, now time.Time) error {
	if handoverID == "" {
		return fmt.Errorf("%w: a hand-over needs its id", ErrInvalid)
	}
	return l.assign(newAssignee, assignedBy, actOperatorID, reason, handoverID, true, now)
}

func (l *CrmLead) assign(newAssignee, assignedBy, actOperatorID, reason, batchID string, handover bool, now time.Time) error {
	if batchID != "" {
		if err := validateUUIDString("batch id", batchID); err != nil {
			return err
		}
	}
	if err := validateUUIDString("assignee membership id", strings.TrimSpace(newAssignee)); err != nil {
		return err
	}
	by, err := NewMovedBy(assignedBy, actOperatorID)
	if err != nil {
		return err
	}
	if l.assigneeMembershipID == newAssignee {
		return nil // idempotent
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrInvalid)
	}
	previous := l.assigneeMembershipID
	l.assigneeMembershipID = newAssignee
	l.pendingOwner = OwnerKeys{} // an owner by any path ends the wait (a hand assignment wins)
	l.assignedAt = now
	l.assignmentVersion++
	l.recordEvent(AssignedEvent{
		LeadID:                 l.id,
		TenantID:               l.tenantID,
		PreviousAssignee:       previous,
		AssigneeMembershipID:   newAssignee,
		AssignedByMembershipID: by.Member,
		ActOperatorID:          by.Operator,
		Reason:                 reason,
		At:                     now,
		Version:                l.assignmentVersion,
		BatchID:                batchID,
		Handover:               handover,
	})
	return nil
}

// ChangeStage transitions to a new (non-terminal) stage per the state
// machine in [stage.go]. Convert / Lose use dedicated methods.
//
// Idempotent on self-transition. Rejects skips + backtracks + terminal
// transitions (caller must use Convert / Lose for those).
//
// `reason` is optional — sales executives may attach context for the
// audit log + downstream subscribers.
//
// `now` is the injected wall-clock (Pure Domain canon — ADR 0047).
func (l *CrmLead) ChangeStage(newStage Stage, changedBy, reason string, now time.Time) error {
	return l.ChangeStageInBatch(newStage, changedBy, reason, "", now)
}

// ChangeStageInBatch is [CrmLead.ChangeStage] made by a bulk call: the event names the call (batchID, a UUID).
func (l *CrmLead) ChangeStageInBatch(newStage Stage, changedBy, reason, batchID string, now time.Time) error {
	if err := validateOptionalUUID("batch id", batchID); err != nil {
		return err
	}
	if !newStage.IsValid() {
		return fmt.Errorf("%w: target stage %q invalid", ErrInvalid, newStage)
	}
	if newStage == StageConverted || newStage == StageLost {
		return fmt.Errorf("%w: use Convert / Lose for terminal transitions", ErrInvalid)
	}
	if err := textlimit.NoNUL("reason", reason); err != nil { // U+0000 cannot be stored by any consumer of the event
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := validateUUIDString("changed-by membership id", strings.TrimSpace(changedBy)); err != nil {
		return err
	}
	if l.stage.IsTerminal() {
		return fmt.Errorf("%w: stage=%s; stage change not allowed", ErrTerminal, l.stage)
	}
	if l.stage == newStage {
		return nil // idempotent no-op
	}
	if !slices.Contains(l.stage.Next(), newStage) {
		return fmt.Errorf("%w: cannot transition %s → %s", ErrInvalid, l.stage, newStage)
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrInvalid)
	}
	old := l.stage
	l.stage = newStage
	l.recordEvent(StageChangedEvent{
		LeadID:                l.id,
		TenantID:              l.tenantID,
		OldStage:              old,
		NewStage:              newStage,
		ChangedByMembershipID: changedBy,
		Reason:                reason,
		At:                    now,
		BatchID:               batchID,
	})
	return nil
}

// ChangeTemperature transitions on the independent temperature axis.
// Allowed at any non-terminal stage. Idempotent on self-transition.
//
// `now` is the injected wall-clock (Pure Domain canon — ADR 0047).
func (l *CrmLead) ChangeTemperature(newTemp Temperature, changedBy string, now time.Time) error {
	return l.ChangeTemperatureInBatch(newTemp, changedBy, "", now)
}

// ChangeTemperatureInBatch is [CrmLead.ChangeTemperature] made by a bulk call: the event names the call.
func (l *CrmLead) ChangeTemperatureInBatch(newTemp Temperature, changedBy, batchID string, now time.Time) error {
	if err := validateOptionalUUID("batch id", batchID); err != nil {
		return err
	}
	if !newTemp.IsValid() {
		return fmt.Errorf("%w: target temperature %q invalid", ErrInvalid, newTemp)
	}
	if err := validateUUIDString("changed-by membership id", strings.TrimSpace(changedBy)); err != nil {
		return err
	}
	if l.stage.IsTerminal() {
		return fmt.Errorf("%w: stage=%s; temperature change not allowed", ErrTerminal, l.stage)
	}
	if l.temperature == newTemp {
		return nil // idempotent
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrInvalid)
	}
	old := l.temperature
	l.temperature = newTemp
	l.recordEvent(TemperatureChangedEvent{
		LeadID:                l.id,
		TenantID:              l.tenantID,
		OldTemperature:        old,
		NewTemperature:        newTemp,
		ChangedByMembershipID: changedBy,
		At:                    now,
		BatchID:               batchID,
	})
	return nil
}

// Convert is the terminal-success transition. Refuses if the lead is
// already in any terminal stage (no Lost → Converted resurrection).
//
// On success, the lead transitions to [StageConverted], records the
// timestamp + actor, and emits [ConvertedEvent] (which is the future
// Orders module's create-trigger per ADR 0060).
//
// `now` is the injected wall-clock (Pure Domain canon — ADR 0047).
func (l *CrmLead) Convert(convertedBy string, now time.Time) error {
	return l.ConvertInBatch(convertedBy, "", now)
}

// ConvertInBatch is [CrmLead.Convert] made by a bulk call: the event names the call (batchID, a UUID).
func (l *CrmLead) ConvertInBatch(convertedBy, batchID string, now time.Time) error {
	if err := validateOptionalUUID("batch id", batchID); err != nil {
		return err
	}
	if err := validateUUIDString("converted-by membership id", strings.TrimSpace(convertedBy)); err != nil {
		return err
	}
	if l.stage.IsTerminal() {
		return fmt.Errorf("%w: stage=%s; conversion not allowed", ErrTerminal, l.stage)
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrInvalid)
	}
	l.convertedFrom = l.stage
	l.stage = StageConverted
	l.conversionUndoFailedReason = ""
	l.convertedAt = now
	l.convertedByMembershipID = convertedBy
	l.recordEvent(ConvertedEvent{
		LeadID:                  l.id,
		TenantID:                l.tenantID,
		ConvertedByMembershipID: convertedBy,
		At:                      now,
		BatchID:                 batchID,
	})
	l.recordCustomerPhone(now)
	return nil
}

// recordCustomerPhone records the phone of a lead that is a customer; any other lead, or one with no phone, records nothing.
func (l *CrmLead) recordCustomerPhone(at time.Time) {
	if l.stage == StageConverted && l.profile.PhoneE164 != "" {
		l.recordEvent(CustomerPhoneSetEvent{LeadID: l.id, TenantID: l.tenantID, PhoneE164: l.profile.PhoneE164, At: at})
	}
}

// Lose is the terminal-failure transition. Refuses if the lead is
// already in any terminal stage.
//
// `reason` is REQUIRED (audit doctrine — `data-retention.md`); empty
// returns [ErrInvalid].
//
// `now` is the injected wall-clock (Pure Domain canon — ADR 0047).
func (l *CrmLead) Lose(lostBy string, code LostReasonCode, reason string, now time.Time) error {
	return l.LoseInBatch(lostBy, code, reason, "", now)
}

// LoseInBatch is [CrmLead.Lose] made by a bulk call: the event names the call (batchID, a UUID).
func (l *CrmLead) LoseInBatch(lostBy string, code LostReasonCode, reason, batchID string, now time.Time) error {
	if err := validateOptionalUUID("batch id", batchID); err != nil {
		return err
	}
	if err := validateUUIDString("lost-by membership id", strings.TrimSpace(lostBy)); err != nil {
		return err
	}
	if _, err := ParseLostReasonCode(code.String()); err != nil {
		return err
	}
	if code == LostOther && strings.TrimSpace(reason) == "" {
		return fmt.Errorf("%w: the reason %q needs its words", ErrInvalid, LostOther)
	}
	if err := textlimit.Bytes("reason", reason, lostReasonMax); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if l.stage.IsTerminal() {
		return fmt.Errorf("%w: stage=%s; lose not allowed", ErrTerminal, l.stage)
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrInvalid)
	}
	l.stage = StageLost
	l.lostAt = now
	l.lostByMembershipID = lostBy
	l.lostReason = reason
	l.lostReasonCode = code
	l.recordEvent(LostEvent{
		LeadID:             l.id,
		TenantID:           l.tenantID,
		LostByMembershipID: lostBy,
		Reason:             reason,
		ReasonCode:         code,
		At:                 now,
		BatchID:            batchID,
	})
	return nil
}

// Reopen brings a lost lead back to contacted; the only way out of a terminal stage. The loss it undoes stays in
// the audit trail, not on the lead.
func (l *CrmLead) Reopen(by string, now time.Time) error {
	if err := validateUUIDString("reopened-by membership id", strings.TrimSpace(by)); err != nil {
		return err
	}
	if l.stage != StageLost {
		return fmt.Errorf("%w: stage=%s", ErrNotLost, l.stage)
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrInvalid)
	}
	l.stage = StageContacted
	l.lostAt, l.lostByMembershipID, l.lostReason, l.lostReasonCode = time.Time{}, "", "", ""
	l.recordEvent(ReopenedEvent{LeadID: l.id, TenantID: l.tenantID, ReopenedByMembershipID: by, At: now})
	return nil
}

// ----- Event handling -------------------------------------------------------

// PullEvents drains the recorded domain events and returns them.
// The repository calls this once per Save inside the same transaction
// that persists state, then forwards events to the outbox.
func (l *CrmLead) PullEvents() []Event {
	if len(l.events) == 0 {
		return nil
	}
	out := l.events
	l.events = nil
	return out
}

func (l *CrmLead) recordEvent(e Event) {
	l.events = append(l.events, e)
}

// record is [CrmLead.recordEvent] under the name TestArch_ImportableAggregatesRecordRegistered looks for in
// a factory; the mutators' gate looks for recordEvent. Both gates bind, so the aggregate answers to both names.
func (l *CrmLead) record(e Event) { l.recordEvent(e) }

// ----- Validation helpers ---------------------------------------------------

// trimmed is the profile as it is stored: the name and the place without the spaces around them, so
// the stored name (and the search key derived from it) is what a person sees and types.
func (p Profile) trimmed() Profile {
	p.ContactName = strings.TrimSpace(p.ContactName)
	p.City = strings.TrimSpace(p.City)
	p.District = strings.TrimSpace(p.District)
	p.StateCode = strings.TrimSpace(p.StateCode)
	p.GSTIN = strings.ToUpper(strings.TrimSpace(p.GSTIN))
	p.AddressLine1 = strings.TrimSpace(p.AddressLine1)
	p.AddressLine2 = strings.TrimSpace(p.AddressLine2)
	p.DrugLicenceNumbers = strings.TrimSpace(p.DrugLicenceNumbers)
	p.ContactPerson = strings.TrimSpace(p.ContactPerson)
	p.Channel = strings.TrimSpace(p.Channel)
	p.Campaign = strings.TrimSpace(p.Campaign)
	p.Extra.PanNumber = strings.ToUpper(strings.TrimSpace(p.Extra.PanNumber))
	p.Extra.Email = strings.TrimSpace(p.Extra.Email)
	p.Tags = NormalizeTags(p.Tags)
	// A recorded registration number is the registration: the list filters read these flags.
	p.HasGst = p.HasGst || p.GSTIN != ""
	p.HasDrugLicence = p.HasDrugLicence || p.DrugLicenceNumbers != ""
	return p
}

// stateCodeOf is the GST state code of a state the Platform lead form names as text, as
// gststate.Resolve reads it (code, alpha code, name or a common former name; spacing, case, '&' and
// punctuation folded), else "" (not recorded: the lead cannot be quoted until someone picks its
// state). No guess.
func stateCodeOf(typed string) string {
	if s, ok := gststate.Resolve(typed); ok {
		return s.GSTCode
	}
	return ""
}

// phonePolicy says whether a profile must carry a phone: every lead does, but a customer a workbook
// import created ([NewImported]), whose phone is checked only when present.
type phonePolicy bool

const (
	phoneRequired phonePolicy = true
	phoneOptional phonePolicy = false
)

func validateProfile(p Profile, phone phonePolicy) error {
	if err := validateOrigin(p); err != nil {
		return err
	}
	// contact_name is limited in CHARACTERS, the unit of the column CHECK (length()).
	name := strings.TrimSpace(p.ContactName)
	if err := textlimit.Chars("contact_name", name, contactNameMax); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if n := utf8.RuneCountInString(name); n < contactNameMin {
		return fmt.Errorf("%w: %w: contact_name length %d below the minimum %d", ErrInvalid, ErrContactNameRequired, n, contactNameMin)
	}
	if (phone == phoneRequired || p.PhoneE164 != "") && !isValidIndianMobile(p.PhoneE164) {
		return fmt.Errorf("%w: %w: phone_e164 must match %s, got %q", ErrInvalid, ErrPhoneInvalid, mobileE164Regex, p.PhoneE164)
	}
	if p.Pincode != "" && !pincodePattern.MatchString(p.Pincode) {
		// Canonical India-Post rule (^[1-9][0-9]{5}$) — rejects "000000",
		// short, and long values. The shared-kernel VO
		// common/refdata/pincode is the canon source, but it cannot be
		// imported here: TestArch_DomainHasNoInfraImports bars common/
		// packages outside the pure-VO allow-list (refdata carries a
		// DB-backed Reader interface). So the exact regex is replicated
		// crmlead-locally; both must stay in lockstep with BRD §A-B.1.
		return fmt.Errorf("%w: %w: pincode %q must match %s", ErrInvalid, ErrPincodeInvalid, p.Pincode, pincodeRegex)
	}
	if p.StateCode != "" && !gststate.IsCurrentCode(p.StateCode) {
		return fmt.Errorf("%w: %w: state_code %q is not the GST code of a current state or union territory", ErrInvalid, ErrStateCodeInvalid, p.StateCode)
	}
	if err := validateCustomerColumns(p); err != nil {
		return err
	}
	if err := validateLabels(p); err != nil {
		return err
	}
	if !p.BusinessType.IsValid() {
		return fmt.Errorf("%w: %w: business_type %q not in {PCD, ThirdParty}", ErrInvalid, ErrBusinessTypeInvalid, p.BusinessType)
	}
	if !p.MedicineSystem.IsValid() {
		return fmt.Errorf("%w: %w: medicine_system %q not in {Allopathic, Ayurvedic}", ErrInvalid, ErrMedicineSystemInvalid, p.MedicineSystem)
	}
	if !p.OrderValue.IsValid() {
		return fmt.Errorf("%w: order_value %q not in {Below5000, Upto25000, Upto50000, Above50000}", ErrInvalid, p.OrderValue)
	}
	if !p.BuyTimeline.IsValid() {
		return fmt.Errorf("%w: buy_timeline %q not in {WithinWeek, Within15Days, WithinMonth}", ErrInvalid, p.BuyTimeline)
	}
	return nil
}

// isValidIndianMobile checks the +91 + 10-digit shape without regex
// engine cost (hot path on the subscriber).
func isValidIndianMobile(s string) bool {
	if len(s) != 13 {
		return false
	}
	if s[0] != '+' || s[1] != '9' || s[2] != '1' {
		return false
	}
	for i := 3; i < 13; i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// ValidPincode reports whether s is a pincode a lead may carry: the India-Post rule its profile is held to.
func ValidPincode(s string) bool { return pincodePattern.MatchString(s) }
