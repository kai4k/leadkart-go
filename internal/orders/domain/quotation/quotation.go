// Package quotation owns the [Quotation] aggregate — the proposal that
// precedes an [order.Order] (BRD §4.8 "Kacha Bill").
//
// State machine (strict; no skips, no backtracking):
//
//	draft → revised* → approved (terminal-success)
//	       ↘ rejected (terminal-failure)
//
// Each Revise appends a tuple to the revision chain; the tip is the
// "current" quote, earlier entries are immutable history. Approval
// freezes the tip, which Order then copies into its own confirmed_items
// so Order state is independent of later Quotation changes.
//
// ADR 0063: a separate aggregate, not a child of Order — revisions are
// their own audit need, and merging would force a JSON history column
// that breaks the Order-owns-confirmed / Quotation-owns-proposal split.
package quotation

import (
	"errors"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/common/drugschedule"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
)

// ErrInvalid is the sentinel for invariant violations (ctor + mutator).
// Map to HTTP 422 at the port boundary.
var ErrInvalid = errors.New("quotation: invalid")

// ErrInvalidTransition is returned by a mutator called against a
// terminal or non-precondition state. Map to HTTP 409 Conflict.
var ErrInvalidTransition = errors.New("quotation: invalid state transition")

// ID is a UUIDv7 minted at command-handler time.
type ID string

// IsZero reports whether id is unset.
func (id ID) IsZero() bool { return id == "" }

// String returns the underlying UUID string.
func (id ID) String() string { return string(id) }

// CustomerLeadID references the source crm.crm_leads row. A string, not
// a CRM type, to avoid an Orders → CRM domain import.
type CustomerLeadID string

// IsZero reports whether c is unset.
func (c CustomerLeadID) IsZero() bool { return c == "" }

// String returns the underlying UUID string.
func (c CustomerLeadID) String() string { return string(c) }

// LineItem is one product row on a revision. Prices are int64 paise
// (ADR 0061); Quantity is in units (pack semantics live in app layer).
// Every price comes from the product master ([PriceLine]); ListRatePaise is
// the rate the line's discount is measured against, DiscountBps the discount
// off it. RateOverridden marks a sale rate a permitted member typed (where the
// company allows it, pricing.rate_override); its DiscountBps is measured from it.
type LineItem struct {
	ProductID     string
	SKU           string
	Description   string
	Quantity      int32
	UnitMrpPaise  int64
	ListRatePaise int64
	DiscountBps   int32
	UnitSalePaise int64
	GstRateBps    int32 // basis points (18% = 1800)
	// HSN is the product's HSN code from the product master, stamped when the line is priced (the
	// invoice prints it; GSTR-1 summarises by it).
	HSN string
	// Schedule is stamped with the price, so a confirm judges the goods as they were quoted.
	Schedule       drugschedule.Schedule
	RateOverridden bool
	// PriceSource is where ListRatePaise came from: a price list's id, [PriceFromProduct] or
	// [PriceFromMRP] ("" on lines priced before price lists). PTSRateMissing flags a PTS customer
	// priced at PTR.
	PriceSource    string
	PTSRateMissing bool
	// SchemeID is the free-quantity scheme the line was priced under, "" when none. FreeQuantity are
	// the units it gives: reserved and shipped with Quantity, worth nothing. SchemeValuation is how the
	// company presented schemes when the line was priced (pricing.scheme_valuation), frozen with it.
	SchemeID        string
	FreeQuantity    int32
	SchemeValuation string
	// Batches are the batches an invoice line ships; a quotation's or order's line has none.
	Batches []LineBatch
}

// Units is what leaves the warehouse for the line: billed and free.
func (li LineItem) Units() int64 { return int64(li.Quantity) + int64(li.FreeQuantity) }

// LineBatch is the part of an invoice line shipped from one batch.
type LineBatch struct {
	BatchID, BatchNumber string
	ExpiryMonth          string // "YYYY-MM"
	ManufacturerName     string // the maker on the packs (Drugs Rules 65(5)), "" when not recorded
	ManufacturedOn       string // "YYYY-MM-DD", "" when not recorded
	MRPPaise, Quantity   int64
}

// Totals of a set of lines are [ComputeTotals] on the document's [TaxBasis]: the one money rule of a
// quotation, the order made from it and its invoice (RW2-1, PUR-I26).

// Validate enforces per-item invariants. Used by ctor + mutators.
func (li LineItem) Validate() error {
	if li.ProductID == "" {
		return fmt.Errorf("%w: line.product_id required", ErrInvalid)
	}
	if li.SKU == "" {
		return fmt.Errorf("%w: line.sku required", ErrInvalid)
	}
	// The items are stored as jsonb, which cannot hold U+0000.
	if err := textlimit.NoNUL("sku", li.SKU); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := textlimit.NoNUL("description", li.Description); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := textlimit.NoNUL("hsn", li.HSN); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := textlimit.NoNUL("scheme_id", li.SchemeID); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if li.FreeQuantity < 0 {
		return fmt.Errorf("%w: line.free_quantity must not be negative (got %d)", ErrInvalid, li.FreeQuantity)
	}
	if li.Quantity <= 0 {
		return fmt.Errorf("%w: line.quantity must be positive (got %d)", ErrInvalid, li.Quantity)
	}
	if li.UnitSalePaise <= 0 {
		return fmt.Errorf("%w: line.unit_sale_paise must be positive", ErrInvalid)
	}
	if li.UnitMrpPaise > 0 && li.UnitSalePaise > li.UnitMrpPaise {
		// Sale > MRP violates DPCO; reject at the boundary so it never
		// rides through to Approval.
		return fmt.Errorf("%w: line.unit_sale_paise (%d) exceeds line.unit_mrp_paise (%d)",
			ErrInvalid, li.UnitSalePaise, li.UnitMrpPaise)
	}
	if !commercepolicy.IsGSTSlab(int(li.GstRateBps)) {
		return fmt.Errorf("%w: line.gst_rate_bps must be a GST slab %v (got %d)", ErrInvalid, commercepolicy.GSTSlabsBps(), li.GstRateBps)
	}
	if li.DiscountBps < 0 || li.DiscountBps >= FullDiscountBps {
		return fmt.Errorf("%w: line.discount_bps must be 0..%d (got %d)", ErrInvalid, FullDiscountBps-1, li.DiscountBps)
	}
	if li.ListRatePaise > 0 && li.UnitSalePaise > li.ListRatePaise {
		return fmt.Errorf("%w: line.unit_sale_paise (%d) exceeds line.list_rate_paise (%d)", ErrInvalid, li.UnitSalePaise, li.ListRatePaise)
	}
	return nil
}

// Revision is one tuple in the quotation's history chain.
type Revision struct {
	Number              int64 // 1-indexed
	Items               []LineItem
	Note                string
	RevisedAt           time.Time
	RevisedByMembership memberid.ID
	// TaxBasis is the place of supply, the company's state and the round-off rule the revision is
	// taxed on, read when the revision was made: the order made from it copies it.
	TaxBasis TaxBasis
}

// Totals is the revision's money by [ComputeTotals] under rule.
func (r Revision) Totals(rule TaxRule) (Totals, error) {
	return ComputeTotals(r.Items, r.TaxBasis, rule)
}

// State is the lifecycle position of the Quotation aggregate.
type State string

// Closed catalogue. Wire-stable lowercase; must match the state CHECK
// constraint on orders.quotations.
const (
	StateDraft    State = "draft"
	StateApproved State = "approved"
	StateRejected State = "rejected"
)

// String returns the wire form.
func (s State) String() string { return string(s) }

// IsTerminal reports whether the state allows NO further transitions.
func (s State) IsTerminal() bool { return s == StateApproved || s == StateRejected }

// IsValid reports whether s is a known catalogue entry.
func (s State) IsValid() bool {
	switch s {
	case StateDraft, StateApproved, StateRejected:
		return true
	}
	return false
}

// ParseState parses an untrusted string into a [State], or returns
// [ErrInvalid] wrapping the bad value.
func ParseState(raw string) (State, error) {
	s := State(raw)
	if !s.IsValid() {
		return "", fmt.Errorf("%w: state %q not in catalogue", ErrInvalid, raw)
	}
	return s, nil
}

// Quotation is the aggregate root. One row in orders.quotations;
// revisions live in orders.quotation_revisions keyed by
// (tenant_id, quotation_id, number).
type Quotation struct {
	id                     ID
	tenantID               tenancy.ID
	customerLeadID         CustomerLeadID
	state                  State
	revisions              []Revision
	approvedAt             *time.Time
	approvedByMembershipID *memberid.ID
	rejectedAt             *time.Time
	rejectedByMembershipID *memberid.ID
	rejectionReason        string
	createdAt              time.Time
	createdByMembershipID  memberid.ID

	// numberSeq is the quotation's place in the company's quotation sequence (LB-8): QT-0935 is seq 935.
	numberSeq int64

	// creditTermsDays is the credit terms the quotation asks for (nil = the customer's standard terms).
	creditTermsDays *int

	events []Event
}

// MaxCreditTermsDays is the longest credit terms a quotation may ask for.
const MaxCreditTermsDays = 365

func validTerms(days *int) error {
	if days != nil && (*days < 0 || *days > MaxCreditTermsDays) {
		return fmt.Errorf("%w: credit_terms_days must be between 0 and %d", ErrInvalid, MaxCreditTermsDays)
	}
	return nil
}

// CreditTermsDays is the credit terms the quotation asks for, nil for the standard terms.
func (q *Quotation) CreditTermsDays() *int { return q.creditTermsDays }

// NewInput is the constructor input for a fresh draft quotation.
type NewInput struct {
	ID                    ID
	TenantID              tenancy.ID
	CustomerLeadID        CustomerLeadID
	InitialItems          []LineItem
	InitialNote           string
	CreatedByMembershipID memberid.ID
	Now                   time.Time
	// NumberSeq is the allocated quotation number (documentnumber.Allocator), positive.
	NumberSeq int64
	// CreditTermsDays asks for credit terms for this quotation's order (nil = the standard terms).
	CreditTermsDays *int
	// TaxBasis is what revision 1 is taxed on ([NewTaxBasis]): both states are required.
	TaxBasis TaxBasis
}

// checkItems validates a revision's lines and its tax basis. Whether the tax rule takes each line's
// rate is the app's question before the revision is made ([ComputeTotals] with the injected rule).
func checkItems(items []LineItem, basis TaxBasis) error {
	if len(items) == 0 || len(items) > MaxLineItems {
		return fmt.Errorf("%w: a revision holds 1..%d lines", ErrInvalid, MaxLineItems)
	}
	for i := range items {
		if err := items[i].Validate(); err != nil {
			return fmt.Errorf("%w: item[%d]: %w", ErrInvalid, i, err)
		}
	}
	return basis.Validate()
}

// New constructs a draft Quotation seeded with revision 1. A nil error
// means the aggregate is valid by construction.
func New(in NewInput) (*Quotation, error) {
	if in.ID.IsZero() {
		return nil, fmt.Errorf("%w: id required", ErrInvalid)
	}
	if in.TenantID == "" {
		return nil, fmt.Errorf("%w: tenant_id required", ErrInvalid)
	}
	if in.CustomerLeadID.IsZero() {
		return nil, fmt.Errorf("%w: customer_lead_id required", ErrInvalid)
	}
	if in.CreatedByMembershipID == "" {
		return nil, fmt.Errorf("%w: created_by_membership_id required", ErrInvalid)
	}
	if in.Now.IsZero() {
		return nil, fmt.Errorf("%w: now required", ErrInvalid)
	}
	if in.NumberSeq <= 0 {
		return nil, fmt.Errorf("%w: number_seq required (allocate via documentnumber.Allocator)", ErrInvalid)
	}
	if err := validTerms(in.CreditTermsDays); err != nil {
		return nil, err
	}
	if err := checkItems(in.InitialItems, in.TaxBasis); err != nil {
		return nil, err
	}
	if err := textlimit.NoNUL("note", in.InitialNote); err != nil { // stored in the jsonb revision
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	itemsCopy := make([]LineItem, len(in.InitialItems))
	copy(itemsCopy, in.InitialItems)

	q := &Quotation{
		id:             in.ID,
		tenantID:       in.TenantID,
		customerLeadID: in.CustomerLeadID,
		state:          StateDraft,
		revisions: []Revision{{
			Number:              1,
			Items:               itemsCopy,
			Note:                strings.TrimSpace(in.InitialNote),
			RevisedAt:           in.Now,
			RevisedByMembership: in.CreatedByMembershipID,
			TaxBasis:            in.TaxBasis,
		}},
		createdAt:             in.Now,
		createdByMembershipID: in.CreatedByMembershipID,
		numberSeq:             in.NumberSeq,
		creditTermsDays:       in.CreditTermsDays,
	}
	q.recordEvent(CreatedEvent{
		QuotationID:           q.id,
		TenantID:              q.tenantID,
		CustomerLeadID:        q.customerLeadID,
		LineItemCount:         int64(len(itemsCopy)),
		CreatedAt:             q.createdAt,
		CreatedByMembershipID: q.createdByMembershipID,
	})
	return q, nil
}

// Snapshot is the persistence-layer DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID                     ID
	TenantID               tenancy.ID
	CustomerLeadID         CustomerLeadID
	State                  State
	Revisions              []Revision
	ApprovedAt             *time.Time
	ApprovedByMembershipID *memberid.ID
	RejectedAt             *time.Time
	RejectedByMembershipID *memberid.ID
	RejectionReason        string
	CreatedAt              time.Time
	CreatedByMembershipID  memberid.ID
	NumberSeq              int64
	CreditTermsDays        *int
}

// UnmarshalFromDB rehydrates the aggregate without re-validating; the
// DB is the source of truth here.
func UnmarshalFromDB(s Snapshot) *Quotation {
	revs := make([]Revision, len(s.Revisions))
	copy(revs, s.Revisions)
	return &Quotation{
		id:                     s.ID,
		tenantID:               s.TenantID,
		customerLeadID:         s.CustomerLeadID,
		state:                  s.State,
		revisions:              revs,
		approvedAt:             s.ApprovedAt,
		approvedByMembershipID: s.ApprovedByMembershipID,
		rejectedAt:             s.RejectedAt,
		rejectedByMembershipID: s.RejectedByMembershipID,
		rejectionReason:        s.RejectionReason,
		createdAt:              s.CreatedAt,
		createdByMembershipID:  s.CreatedByMembershipID,
		numberSeq:              s.NumberSeq,
		creditTermsDays:        s.CreditTermsDays,
	}
}

// ----- Getters --------------------------------------------------------------

// ID returns the aggregate identity.
func (q *Quotation) ID() ID { return q.id }

// NumberSeq is the quotation's place in the company's quotation sequence (QT-0935 is 935).
func (q *Quotation) NumberSeq() int64 { return q.numberSeq }

// TenantID returns the owning tenant.
func (q *Quotation) TenantID() tenancy.ID { return q.tenantID }

// CustomerLeadID returns the source CRM lead.
func (q *Quotation) CustomerLeadID() CustomerLeadID { return q.customerLeadID }

// State returns the current lifecycle state.
func (q *Quotation) State() State { return q.state }

// Revisions returns a defensive copy of the chain; the tip is last.
func (q *Quotation) Revisions() []Revision {
	out := make([]Revision, len(q.revisions))
	copy(out, q.revisions)
	return out
}

// CurrentRevision returns the tip. Construction guarantees len >= 1.
func (q *Quotation) CurrentRevision() Revision { return q.revisions[len(q.revisions)-1] }

// ApprovedAt returns the approval timestamp, or nil when not approved.
func (q *Quotation) ApprovedAt() *time.Time { return q.approvedAt }

// ApprovedByMembershipID returns the approver, or nil.
func (q *Quotation) ApprovedByMembershipID() *memberid.ID { return q.approvedByMembershipID }

// RejectedAt returns the rejection timestamp, or nil when not rejected.
func (q *Quotation) RejectedAt() *time.Time { return q.rejectedAt }

// RejectedByMembershipID returns the rejector, or nil.
func (q *Quotation) RejectedByMembershipID() *memberid.ID { return q.rejectedByMembershipID }

// RejectionReason returns the operator-supplied reason on reject.
func (q *Quotation) RejectionReason() string { return q.rejectionReason }

// CreatedAt returns the creation timestamp.
func (q *Quotation) CreatedAt() time.Time { return q.createdAt }

// CreatedByMembershipID returns the actor who raised the quote.
func (q *Quotation) CreatedByMembershipID() memberid.ID { return q.createdByMembershipID }

// ----- State transitions ----------------------------------------------------

// ReviseInput is the input for [Quotation.Revise]. Note is optional and
// shows up on the audit trail.
type ReviseInput struct {
	Items               []LineItem
	Note                string
	RevisedByMembership memberid.ID
	Now                 time.Time
	// CreditTermsDays is the credit terms the revision asks for, like its items: a revision is whole,
	// so nil goes back to the customer's standard terms (RCV-M12).
	CreditTermsDays *int
	// TaxBasis is what the revision is taxed on, read afresh for each revision (the lead's state may
	// have been corrected since the last one).
	TaxBasis TaxBasis
}

// MaxRevisions caps the negotiation history. The full revision list persists
// as one JSONB column rewritten on every Revise, so an unbounded history is
// O(N²) marshal work over the quotation's lifetime + row bloat; 50 rounds is
// far beyond any real negotiation. Hitting the cap means start a fresh quote.
const MaxRevisions = 50

// Revise appends a revision with the supplied items. Rejected in
// terminal states; items must be non-empty and each [LineItem.Validate].
func (q *Quotation) Revise(in ReviseInput) error {
	if q.state.IsTerminal() {
		return fmt.Errorf("%w: cannot revise quotation in state %s", ErrInvalidTransition, q.state)
	}
	if len(q.revisions) >= MaxRevisions {
		return fmt.Errorf("%w: revision limit %d reached — raise a fresh quotation", ErrInvalid, MaxRevisions)
	}
	if err := checkItems(in.Items, in.TaxBasis); err != nil {
		return err
	}
	if err := textlimit.NoNUL("note", in.Note); err != nil { // stored in the jsonb revision
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := validTerms(in.CreditTermsDays); err != nil {
		return err
	}
	if in.RevisedByMembership == "" {
		return fmt.Errorf("%w: revised_by required", ErrInvalid)
	}
	if in.Now.IsZero() {
		return fmt.Errorf("%w: now required", ErrInvalid)
	}

	itemsCopy := make([]LineItem, len(in.Items))
	copy(itemsCopy, in.Items)
	rev := Revision{
		Number:              int64(len(q.revisions)) + 1,
		Items:               itemsCopy,
		Note:                strings.TrimSpace(in.Note),
		RevisedAt:           in.Now,
		RevisedByMembership: in.RevisedByMembership,
		TaxBasis:            in.TaxBasis,
	}
	q.revisions = append(q.revisions, rev)
	q.creditTermsDays = in.CreditTermsDays
	q.recordEvent(RevisedEvent{
		QuotationID:         q.id,
		TenantID:            q.tenantID,
		RevisionNumber:      rev.Number,
		LineItemCount:       int64(len(itemsCopy)),
		Note:                rev.Note,
		RevisedAt:           rev.RevisedAt,
		RevisedByMembership: rev.RevisedByMembership,
	})
	return nil
}

// Approve flips state to approved, freezing the tip as the
// authoritative snapshot. Idempotent (re-approve is a no-op, no event);
// errors if already rejected.
func (q *Quotation) Approve(approverID memberid.ID, now time.Time) error {
	if q.state == StateApproved {
		return nil
	}
	if q.state == StateRejected {
		return fmt.Errorf("%w: cannot approve rejected quotation", ErrInvalidTransition)
	}
	if approverID == "" {
		return fmt.Errorf("%w: approver required", ErrInvalid)
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrInvalid)
	}
	q.state = StateApproved
	q.approvedAt = &now
	q.approvedByMembershipID = &approverID
	q.recordEvent(ApprovedEvent{
		QuotationID:            q.id,
		TenantID:               q.tenantID,
		CustomerLeadID:         q.customerLeadID,
		ApprovedRevisionNumber: q.CurrentRevision().Number,
		ApprovedAt:             now,
		ApprovedByMembership:   approverID,
	})
	return nil
}

// Reject flips state to rejected with the given reason. Idempotent;
// errors if already approved.
func (q *Quotation) Reject(rejectorID memberid.ID, reason string, now time.Time) error {
	if q.state == StateRejected {
		return nil
	}
	if q.state == StateApproved {
		return fmt.Errorf("%w: cannot reject approved quotation", ErrInvalidTransition)
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return fmt.Errorf("%w: rejection reason required", ErrInvalid)
	}
	if err := textlimit.NoNUL("reason", reason); err != nil { // a text column cannot hold U+0000
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if rejectorID == "" {
		return fmt.Errorf("%w: rejector required", ErrInvalid)
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrInvalid)
	}
	q.state = StateRejected
	q.rejectedAt = &now
	q.rejectedByMembershipID = &rejectorID
	q.rejectionReason = reason
	q.recordEvent(RejectedEvent{
		QuotationID:          q.id,
		TenantID:             q.tenantID,
		Reason:               reason,
		RejectedAt:           now,
		RejectedByMembership: rejectorID,
	})
	return nil
}

// ----- Events --------------------------------------------------------------

// PullEvents drains and returns recorded events. The repo calls this
// inside the persist tx so events commit atomically with the state.
func (q *Quotation) PullEvents() []Event {
	if len(q.events) == 0 {
		return nil
	}
	out := q.events
	q.events = nil
	return out
}

func (q *Quotation) recordEvent(e Event) { q.events = append(q.events, e) }
