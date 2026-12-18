package platformlead

import (
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// PurchaseState is where a purchase stands in the purchase saga (ADR 0086): requested and holding a slot (pending),
// charged (confirmed), or refused by the account (failed, the slot released).
type PurchaseState string

// The three purchase states.
const (
	PurchasePending   PurchaseState = "pending"
	PurchaseConfirmed PurchaseState = "confirmed"
	PurchaseFailed    PurchaseState = "failed"
)

// PurchaseID is the purchase's UUID; it also rides the account's ledger entry and LeadPurchasedV1.
type PurchaseID string

// String returns the UUID string.
func (p PurchaseID) String() string { return string(p) }

// LeadPurchase is one company's purchase of the lead: a child of the lead aggregate (the sale limit and
// one-purchase-per-company rule are decided on the lead under its row lock).
type LeadPurchase struct {
	id             PurchaseID
	leadID         ID
	tenantID       TenantID
	membershipID   unverifiedcontact.MembershipID
	listPricePaisa int64
	// assignTo is the member the buyer named to receive the lead in the CRM; empty leaves it in the company's pool.
	assignTo unverifiedcontact.MembershipID
	// confirmedInCrm: the buyer knowingly bought a number their CRM already held.
	confirmedInCrm bool
	pricingMode    string
	amountPaisa    *int64
	state          PurchaseState
	failureCode    string
	purchasedAt    time.Time
	// requestedAt is when the request was last sent: the purchase, or a Try again. The stall clock runs from it.
	requestedAt time.Time
	// crmLeadID is the buyer's CRM lead the purchase landed on, empty until the CRM reports it.
	crmLeadID string
	// crmLinkedExisting: the CRM lead was already the company's (the bought number attached to it) rather than created by the purchase.
	crmLinkedExisting bool
	confirmedAt       *time.Time
	failedAt          *time.Time
}

// PurchaseSnapshot is the persistence form of a purchase.
type PurchaseSnapshot struct {
	ID                PurchaseID
	LeadID            ID
	TenantID          TenantID
	MembershipID      unverifiedcontact.MembershipID
	ListPricePaisa    int64
	AssignTo          unverifiedcontact.MembershipID
	ConfirmedInCrm    bool
	PricingMode       string
	AmountPaisa       *int64
	State             PurchaseState
	FailureCode       string
	PurchasedAt       time.Time
	RequestedAt       time.Time
	CrmLeadID         string
	CrmLinkedExisting bool
	ConfirmedAt       *time.Time
	FailedAt          *time.Time
}

// PurchaseFromDB rehydrates a purchase.
func PurchaseFromDB(s PurchaseSnapshot) *LeadPurchase {
	return &LeadPurchase{
		id: s.ID, leadID: s.LeadID, tenantID: s.TenantID, membershipID: s.MembershipID, assignTo: s.AssignTo, confirmedInCrm: s.ConfirmedInCrm,
		listPricePaisa: s.ListPricePaisa, pricingMode: s.PricingMode, amountPaisa: s.AmountPaisa,
		state: s.State, failureCode: s.FailureCode, purchasedAt: s.PurchasedAt, requestedAt: s.RequestedAt, crmLeadID: s.CrmLeadID, crmLinkedExisting: s.CrmLinkedExisting, confirmedAt: s.ConfirmedAt, failedAt: s.FailedAt,
	}
}

// Snapshot is the persistence form.
func (p *LeadPurchase) Snapshot() PurchaseSnapshot {
	return PurchaseSnapshot{
		ID: p.id, LeadID: p.leadID, TenantID: p.tenantID, MembershipID: p.membershipID, AssignTo: p.assignTo, ConfirmedInCrm: p.confirmedInCrm,
		ListPricePaisa: p.listPricePaisa, PricingMode: p.pricingMode, AmountPaisa: p.amountPaisa,
		State: p.state, FailureCode: p.failureCode, PurchasedAt: p.purchasedAt, RequestedAt: p.requestedAt, CrmLeadID: p.crmLeadID, CrmLinkedExisting: p.crmLinkedExisting, ConfirmedAt: p.confirmedAt, FailedAt: p.failedAt,
	}
}

// ID is the purchase id.
func (p *LeadPurchase) ID() PurchaseID { return p.id }

// LeadID is the lead.
func (p *LeadPurchase) LeadID() ID { return p.leadID }

// TenantID is the buying company.
func (p *LeadPurchase) TenantID() TenantID { return p.tenantID }

// MembershipID is the member who requested it.
func (p *LeadPurchase) MembershipID() unverifiedcontact.MembershipID { return p.membershipID }

// AssignToMembershipID is the member the buyer named to receive the lead (empty: none).
// ConfirmedInCrm reports the buyer confirmed buying a number their CRM already held.
func (p *LeadPurchase) ConfirmedInCrm() bool { return p.confirmedInCrm }

func (p *LeadPurchase) AssignToMembershipID() unverifiedcontact.MembershipID { return p.assignTo }

// ListPricePaisa is the list price when it was requested.
func (p *LeadPurchase) ListPricePaisa() int64 { return p.listPricePaisa }

// PricingMode is the mode the account charged it in (empty until charged).
func (p *LeadPurchase) PricingMode() string { return p.pricingMode }

// AmountPaisa is the amount charged (nil until charged).
func (p *LeadPurchase) AmountPaisa() *int64 { return p.amountPaisa }

// State is where it stands in the saga.
func (p *LeadPurchase) State() PurchaseState { return p.state }

// FailureCode is the refusal code of a failed purchase.
func (p *LeadPurchase) FailureCode() string { return p.failureCode }

// PurchasedAt is when it was requested.
func (p *LeadPurchase) PurchasedAt() time.Time { return p.purchasedAt }

// ConfirmedAt is when it was confirmed (nil: not).
func (p *LeadPurchase) ConfirmedAt() *time.Time { return p.confirmedAt }

// FailedAt is when it failed (nil: not).
func (p *LeadPurchase) FailedAt() *time.Time { return p.failedAt }

// Purchases returns the lead's purchase rows (every state), as loaded.
func (l *PlatformLead) Purchases() []*LeadPurchase { return l.purchases }

// Purchase returns the purchase with the id.
func (l *PlatformLead) Purchase(id PurchaseID) (*LeadPurchase, bool) {
	for _, p := range l.purchases {
		if p.id == id {
			return p, true
		}
	}
	return nil, false
}

// PullNewPurchases drains the purchases requested this session (the repository INSERTs them).
func (l *PlatformLead) PullNewPurchases() []*LeadPurchase {
	out := l.newPurchases
	l.newPurchases = nil
	return out
}

// PullChangedPurchases drains the purchases confirmed or failed this session (the repository UPDATEs them).
func (l *PlatformLead) PullChangedPurchases() []*LeadPurchase {
	out := l.changedPurchases
	l.changedPurchases = nil
	return out
}

// RequestPurchase takes a slot for the company and records the purchase pending. The refusals come in this order: a
// company that already owns the lead or has one in flight is told so first, then an unlisted lead (404 at the port),
// then a sold-out one. The list price is the lead's price at the moment before the slot is taken.
func (l *PlatformLead) RequestPurchase(id PurchaseID, tenant TenantID, by unverifiedcontact.MembershipID, now time.Time, opts ...PurchaseOption) error {
	var o purchaseOptions
	for _, opt := range opts {
		opt(&o)
	}
	if o.assignTo != "" {
		if err := validateUUID("assignee membership", o.assignTo.String()); err != nil {
			return err
		}
	}
	if err := validateUUID("purchase id", id.String()); err != nil {
		return err
	}
	if err := validateUUID("tenant", tenant.String()); err != nil {
		return err
	}
	if err := validateUUID("membership", by.String()); err != nil {
		return err
	}
	for _, p := range l.purchases {
		if p.tenantID != tenant {
			continue
		}
		switch p.state {
		case PurchaseConfirmed:
			return ErrAlreadyOwned
		case PurchasePending:
			return ErrPurchasePending
		}
	}
	switch {
	case l.listing.state != Listed:
		return ErrUnlisted
	case l.listing.purchaseCount >= l.listing.saleLimit:
		return ErrSoldOut
	}
	p := &LeadPurchase{
		id: id, leadID: l.id, tenantID: tenant, membershipID: by, assignTo: o.assignTo, confirmedInCrm: o.confirmedInCrm,
		listPricePaisa: l.listing.currentPrice, state: PurchasePending, purchasedAt: now, requestedAt: now,
	}
	l.purchases = append(l.purchases, p)
	l.newPurchases = append(l.newPurchases, p)
	l.listing.purchaseCount++
	l.listing.currentPrice = l.listing.priceFor(l.listing.purchaseCount)
	l.listing.version++
	l.recordEvent(PurchaseRequestedEvent{
		PlatformLeadID: l.id, PurchaseID: id, TenantID: tenant, MembershipID: by, AssignTo: o.assignTo, ListPricePaisa: p.listPricePaisa,
		At: now,
	})
	return nil
}

// ConfirmPurchase records the account's charge: pending becomes confirmed with the mode and amount charged. Repeating
// the answer is a no-op (false). A failed purchase is never confirmed: the account's answer is final, so it is an error.
func (l *PlatformLead) ConfirmPurchase(id PurchaseID, mode string, amountPaisa int64, now time.Time) (bool, error) {
	p, ok := l.Purchase(id)
	if !ok {
		return false, ErrPurchaseNotFound
	}
	switch p.state {
	case PurchaseConfirmed:
		return false, nil
	case PurchaseFailed:
		return false, fmt.Errorf("%w: purchase %s failed (%s), cannot confirm", ErrPurchaseSettled, id, p.failureCode)
	}
	if amountPaisa < 0 || mode == "" {
		return false, fmt.Errorf("%w: a charge needs a mode and a non-negative amount", ErrInvalid)
	}
	p.state, p.pricingMode, p.amountPaisa = PurchaseConfirmed, mode, &amountPaisa
	p.confirmedAt = &now
	l.changedPurchases = append(l.changedPurchases, p)
	l.recordEvent(PurchaseConfirmedEvent{PlatformLeadID: l.id, PurchaseID: id, At: now})
	return true, nil
}

// FailPurchase records the account's refusal: pending becomes failed with the code, and the slot is released.
// Repeating the answer is a no-op (false). A confirmed purchase never fails: it is an error.
func (l *PlatformLead) FailPurchase(id PurchaseID, code string, now time.Time) (bool, error) {
	p, ok := l.Purchase(id)
	if !ok {
		return false, ErrPurchaseNotFound
	}
	switch p.state {
	case PurchaseFailed:
		return false, nil
	case PurchaseConfirmed:
		return false, fmt.Errorf("%w: purchase %s is confirmed, cannot fail it (%s)", ErrPurchaseSettled, id, code)
	}
	if code == "" {
		return false, fmt.Errorf("%w: a refusal needs its code", ErrInvalid)
	}
	p.state, p.failureCode = PurchaseFailed, code
	p.failedAt = &now
	l.listing.purchaseCount--
	l.listing.currentPrice = l.listing.priceFor(l.listing.purchaseCount)
	l.listing.version++
	l.changedPurchases = append(l.changedPurchases, p)
	l.recordEvent(PurchaseFailedEvent{PlatformLeadID: l.id, PurchaseID: id, TenantID: p.tenantID, MembershipID: p.membershipID, Code: code, At: now})
	return true, nil
}

// PurchaseRequestedEvent records that a company took a slot (platform.lead_purchase_requested.v1).
type PurchaseRequestedEvent struct {
	PlatformLeadID ID
	PurchaseID     PurchaseID
	TenantID       TenantID
	MembershipID   unverifiedcontact.MembershipID
	AssignTo       unverifiedcontact.MembershipID
	ListPricePaisa int64
	At             time.Time
}

func (PurchaseRequestedEvent) isPlatformLeadEvent() {}

// PurchaseConfirmedEvent records that the account charged the purchase. The settle handler emits LeadPurchasedV1 itself.
type PurchaseConfirmedEvent struct {
	PlatformLeadID ID
	PurchaseID     PurchaseID
	At             time.Time
}

func (PurchaseConfirmedEvent) isPlatformLeadEvent() {}

// PurchaseFailedEvent records that the account refused and the slot is back (platform.lead_purchase_failed.v1).
type PurchaseFailedEvent struct {
	PlatformLeadID ID
	PurchaseID     PurchaseID
	TenantID       TenantID
	MembershipID   unverifiedcontact.MembershipID
	Code           string
	At             time.Time
}

func (PurchaseFailedEvent) isPlatformLeadEvent() {}

// RequestedAt is when the request was last sent (the purchase, or its latest Try again).
func (p *LeadPurchase) RequestedAt() time.Time { return p.requestedAt }

// CRMLeadID is the buyer's CRM lead the purchase landed on (empty: the CRM has not reported it).
func (p *LeadPurchase) CRMLeadID() string { return p.crmLeadID }

// CRMLinkedExisting says the CRM lead was the company's already, the bought number attached to it.
func (p *LeadPurchase) CRMLinkedExisting() bool { return p.crmLinkedExisting }

// ResendPurchase restarts a pending purchase's stall clock for a Try again; the request itself is sent again by the
// caller, with the same id. A purchase that is not the lead's is [ErrPurchaseNotFound], one already settled
// [ErrPurchaseSettled].
func (l *PlatformLead) ResendPurchase(id PurchaseID, now time.Time) error {
	p, ok := l.Purchase(id)
	if !ok {
		return ErrPurchaseNotFound
	}
	if p.state != PurchasePending {
		return fmt.Errorf("%w: purchase %s is %s", ErrPurchaseSettled, id, p.state)
	}
	p.requestedAt = now
	l.changedPurchases = append(l.changedPurchases, p)
	return nil
}

// LinkCrmLead records the buyer's CRM lead the confirmed purchase landed on: a lead the CRM created for it, or (existing) the one the
// company already held for the number. The first report stands: the same report again, or a later one, is a no-op (false), so a
// redelivered event writes nothing. A purchase that is not confirmed has no CRM lead ([ErrPurchaseNotConfirmed]); one that is not the
// lead's is [ErrPurchaseNotFound].
func (l *PlatformLead) LinkCrmLead(id PurchaseID, crmLeadID string, existing bool) (bool, error) {
	p, ok := l.Purchase(id)
	if !ok {
		return false, ErrPurchaseNotFound
	}
	if err := validateUUID("crm lead", crmLeadID); err != nil {
		return false, err
	}
	if p.state != PurchaseConfirmed {
		return false, fmt.Errorf("%w: purchase %s is %s", ErrPurchaseNotConfirmed, id, p.state)
	}
	if p.crmLeadID != "" {
		return false, nil
	}
	p.crmLeadID, p.crmLinkedExisting = crmLeadID, existing
	l.changedPurchases = append(l.changedPurchases, p)
	return true, nil
}

// PurchaseOption adjusts a purchase request.
type PurchaseOption func(*purchaseOptions)

type purchaseOptions struct {
	assignTo       unverifiedcontact.MembershipID
	confirmedInCrm bool
}

// AssignTo names the member who receives the lead in the buyer's CRM once it is bought. The caller has already judged that
// the buyer may hand the lead to them.
func AssignTo(member unverifiedcontact.MembershipID) PurchaseOption {
	return func(o *purchaseOptions) { o.assignTo = member }
}

// ConfirmedInCrm records that the buyer confirmed buying a number their CRM already holds.
func ConfirmedInCrm() PurchaseOption { return func(o *purchaseOptions) { o.confirmedInCrm = true } }
