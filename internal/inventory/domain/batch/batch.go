// Package batch defines the Batch aggregate — a per-Product
// manufacturing batch carrying running stock-on-hand.
//
// Per BRD §6.5 + ADR 0061: Batch is its OWN aggregate root (not an
// entity inside Product), referenced by ProductID, with explicit
// optimistic-concurrency token. Vernon IDDD ch.10 rationale:
//   - Batches are high-contention during stock movements (Inbound /
//     Outbound / Adjustment from concurrent Order + PurchaseOrder
//     flows). Loading the whole Product aggregate to mutate one
//     batch's quantity would lock more than needed.
//   - StockMovement is a separate append-only ledger aggregate; both
//     write to Batch.quantity_on_hand transactionally. Splitting Batch
//     out keeps the Product master read-mostly + small.
//
// Tenant-scoped. Composite-FK at the DB level guarantees same-tenant
// linkage to Product (anti-mix-up pattern per database.md).
//
// Optimistic concurrency: explicit `version int64` token (Vernon
// IDDD ch.10 + EF Core canon). Repository writes
// `UPDATE ... WHERE version = $current` + treats rows-affected = 0
// as a conflict — surface as ErrConcurrencyConflict for the app
// layer's retry loop.
package batch

import (
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// validateUUID enforces the H6 reviewer rule: every domain ID must parse as a
// UUID at AGGREGATE-CONSTRUCTION time, not later at the adapter boundary.
func validateUUID(name, val string) error {
	val = strings.TrimSpace(val)
	if val == "" {
		return fmt.Errorf("%w: %s required", ErrInvalid, name)
	}
	if _, err := uuid.Parse(val); err != nil {
		return fmt.Errorf("%w: %s not a valid uuid", ErrInvalid, name)
	}
	return nil
}

// Field bounds (mirror migration CHECK constraints).
const (
	BatchNumberMinLen       = 1
	BatchNumberMaxLen       = 100
	ManufacturerNameMaxLen  = 200
	ManufacturingLicenceMax = 100
	// OpeningStockPendingMaxLen bounds the opening stock an import kept as text ([Batch.OpeningStockPending]).
	OpeningStockPendingMaxLen = 50
)

// MovementType is the closed-set classifier on a single stock-movement
// per BRD §6.5. The Batch aggregate cares about it because Inbound +
// Outbound + Adjustment mutate quantity_on_hand while Reservation +
// Release are non-mutating (Orders module bookkeeping).
type MovementType string

// Closed-set movement types — wire-stable lower-snake strings.
// Match the SQL CHECK constraint on inventory.stock_movements.type.
const (
	MovementInbound     MovementType = "inbound"
	MovementOutbound    MovementType = "outbound"
	MovementAdjustment  MovementType = "adjustment"
	MovementReservation MovementType = "reservation"
	MovementRelease     MovementType = "release"
	// MovementQuarantine sets free units apart as "Not for sale".
	MovementQuarantine MovementType = "quarantine"
	// MovementReleaseQuarantine returns quarantined units to free stock.
	MovementReleaseQuarantine MovementType = "release_quarantine"
	// MovementReturnToMaker takes quarantined units out to the manufacturer (expired
	// stock may be returned to the maker, Drugs Rules, Rule 65(17)). It is NOT a
	// sale and not a write-off: the ledger row says what happened to the units.
	MovementReturnToMaker MovementType = "return_to_maker"
	// MovementWriteOff removes quarantined units from the books. The batch row
	// and the ledger keep the history: it is a state change, never a delete.
	MovementWriteOff MovementType = "write_off"
	// MovementPurchaseReversal takes the free units of a cancelled goods receipt back out. Allowed past
	// expiry: the goods were never ours to keep.
	MovementPurchaseReversal MovementType = "purchase_reversal"
	// MovementRebatchOut and MovementRebatchIn are the two ledger rows of moving units that were
	// recorded under the wrong batch to the right batch of the same product (PBI-23).
	MovementRebatchOut MovementType = "rebatch_out"
	MovementRebatchIn  MovementType = "rebatch_in"
	// MovementCustomerReturn takes units a customer sent back into free stock.
	MovementCustomerReturn MovementType = "customer_return"
	// MovementCustomerReturnQuarantine takes returned units in already set apart as "Not for sale".
	MovementCustomerReturnQuarantine MovementType = "customer_return_quarantine"
	// MovementMakerReturnReversal takes back, set apart, the units of a cancelled debit note's return.
	MovementMakerReturnReversal MovementType = "maker_return_reversal"
	// MovementReversal is the opposite row of a movement made in error ([Batch.ReverseMovement]).
	MovementReversal MovementType = "reversal"
	// MovementCustomerReturnReversal and MovementCustomerReturnQuarantineReversal take a reversed credit note's
	// returned units back out: free ones from free stock, set-apart ones from quarantine.
	MovementCustomerReturnReversal           MovementType = "customer_return_reversal"
	MovementCustomerReturnQuarantineReversal MovementType = "customer_return_quarantine_reversal"
)

// IsValid reports whether m is in the closed catalogue.
func (m MovementType) IsValid() bool {
	switch m {
	case MovementInbound, MovementOutbound, MovementAdjustment,
		MovementReservation, MovementRelease,
		MovementQuarantine, MovementReleaseQuarantine, MovementWriteOff, MovementReturnToMaker, MovementPurchaseReversal,
		MovementRebatchOut, MovementRebatchIn,
		MovementCustomerReturn, MovementCustomerReturnQuarantine, MovementMakerReturnReversal,
		MovementCustomerReturnReversal, MovementCustomerReturnQuarantineReversal,
		MovementReversal:
		return true
	default:
		return false
	}
}

// IsMutating reports whether m changes quantity_on_hand specifically.
// Reservation + Release move quantity_reserved (not quantity_on_hand),
// so they are NOT on-hand-mutating — but they DO mutate batch state
// (the reserved counter + version). See ApplyMovement for the
// true-hold reservation semantics adopted per ADR 0063 §4.
func (m MovementType) IsMutating() bool {
	switch m {
	case MovementInbound, MovementOutbound, MovementAdjustment, MovementWriteOff, MovementReturnToMaker, MovementPurchaseReversal,
		MovementRebatchOut, MovementRebatchIn,
		MovementCustomerReturn, MovementCustomerReturnQuarantine, MovementMakerReturnReversal,
		MovementCustomerReturnReversal, MovementCustomerReturnQuarantineReversal,
		MovementReversal:
		return true
	default:
		return false
	}
}

// ErrInvalid is the sentinel for invariant violations on construction
// + ApplyMovement input validation.
var ErrInvalid = errs.New(errs.KindInvalidInput, "batch", "invalid batch")

// ErrInsufficientStock — Outbound quantity exceeds quantity_on_hand.
var ErrInsufficientStock = errs.New(errs.KindConflict, "batch", "insufficient stock for outbound movement")

// ErrInsufficientAvailable — a Reservation requested more than the batch's
// AVAILABLE quantity (quantity_on_hand − quantity_reserved). This is the
// true-hold oversell guard (ADR 0063 §4): two orders cannot both reserve the
// same physical units.
var ErrInsufficientAvailable = errs.New(errs.KindConflict, "batch", "insufficient available stock to reserve")

// ErrReleaseExceedsReserved — a Release requested more than the batch's
// currently-reserved quantity (a programmer/saga bug; releases must mirror
// prior reservations exactly).
var ErrReleaseExceedsReserved = errs.New(errs.KindInvalidInput, "batch", "release exceeds reserved quantity")

// ErrExpired — the movement is refused because the batch is past its printed
// expiry month: stock cannot be received into it, released from quarantine or
// shipped (outbound), whoever asks. Quarantine, write-off and return to the maker
// stay allowed so expired stock can be set apart and disposed of.
var ErrExpired = errs.New(errs.KindConflict, "batch", "batch is past its printed expiry; the movement is refused")

// ErrInsufficientFree — a quarantine requested more than the batch's free units
// (on hand minus reserved minus already quarantined).
var ErrInsufficientFree = errs.New(errs.KindConflict, "batch", "insufficient free stock to quarantine")

// ErrInsufficientQuarantined — a release or write-off requested more than the
// batch's quarantined units.
var ErrInsufficientQuarantined = errs.New(errs.KindConflict, "batch", "insufficient quarantined stock")

// ErrManufactureDateInFuture — the manufacture date is after the company business
// day: a batch cannot have been made tomorrow.
var ErrManufactureDateInFuture = errs.New(errs.KindInvalidInput, "batch", "manufacture_date is in the future")

// ErrExpiryMissing — the movement would reserve or sell units of a batch that has no printed
// expiry (an imported batch, its expiry_date missing): it takes stock in and may be corrected,
// quarantined, written off or returned to the maker, but nothing is reserved or shipped until the
// expiry is filled (preflight M11).
var ErrExpiryMissing = errs.New(errs.KindConflict, "batch", "batch has no expiry; it cannot be reserved or sold")

// ErrBatchNumberMissing — the movement would reserve or sell units of a batch that has no batch number
// (an imported batch: MARG's "no batch" row, owner 2026-12-14). The number is printed on every pharma
// invoice, so nothing is reserved or shipped until a person sets it ([Batch.Fill]); its stock counts and
// may be corrected, quarantined or written off meanwhile, as [ErrExpiryMissing].
var ErrBatchNumberMissing = errs.New(errs.KindConflict, "batch", "batch has no batch number; it cannot be reserved or sold")

// ErrConcurrencyConflict — the optimistic concurrency check failed:
// another writer modified the batch between load + persist. Adapter
// surfaces this; the application handler retries with the fresh row.
var ErrConcurrencyConflict = errs.New(errs.KindConflict, "batch", "concurrent modification; retry")

// ID is the Batch primary key (UUIDv7 string form).
type ID string

// IsZero reports whether ID is unset.
func (i ID) IsZero() bool { return i == "" }

// String returns the underlying UUID string.
func (i ID) String() string { return string(i) }

// Spec is the wire-stable input to [New].
type Spec struct {
	BatchNumber                string
	ManufactureDate            time.Time
	ExpiryDate                 time.Time
	ManufacturerName           string
	ManufacturingLicenceNumber string
	MRPPaise                   int64
	PurchasePricePaise         int64
}

// Batch is the aggregate root.
//
// Invariants enforced by [New] + [ApplyMovement]:
//   - id + productID + tenantID non-zero
//   - batchNumber trimmed 1..100
//   - manufacturerName trimmed 1..200
//   - manufacturingLicenceNumber trimmed 1..100
//   - mrpPaise >= 0 (Stripe canon: int64 minor units, never float)
//   - purchasePricePaise >= 0
//   - expiryDate non-zero, the last day of the printed month; manufactureDate optional
//     (owner 2026-12-07), and when present the expiry follows it
//
// [NewImported] (the workbook importer) relaxes the printed fields: expiry, MRP, purchase price,
// manufacturer name and licence may be missing ([Batch.MissingFields] names them), and are set
// later by [Batch.Fill], never changed or cleared. A batch without an expiry takes stock in but
// is never reserved or sold ([ErrExpiryMissing]).
//   - quantityOnHand >= 0 at all times
//   - quantityReserved >= 0 and quantityReserved <= quantityOnHand at all
//     times (available = on-hand − reserved is never negative)
type Batch struct {
	id                         ID
	productID                  product.ID
	tenantID                   tenancy.ID
	batchNumber                string
	manufactureDate            time.Time
	expiryDate                 time.Time
	manufacturerName           string
	manufacturingLicenceNumber string
	mrpPaise                   int64
	purchasePricePaise         int64
	// hasMRP and hasPurchasePrice are false for an imported batch without them (missing).
	hasMRP           bool
	hasPurchasePrice bool
	// supplierID is the supplier an import resolved the manufacturer to; "" when none
	// (a soft reference: the supplier lives in Purchase).
	supplierID string
	// pendingMakerKey is the source key of the supplier an import named as the maker before it landed; ended
	// by [Batch.LinkMaker] or by a person naming the maker ([Batch.Fill]). "" otherwise.
	pendingMakerKey string
	// openingStockPending is the opening stock an import could not take in (a fraction, never rounded), as
	// the file had it: the gap [FieldOpeningStock] until any movement counts the stock in. "" otherwise.
	openingStockPending string
	// committedAt is when the batch was first reserved, sold or returned to its maker; zero until then.
	// Set once, never cleared.
	committedAt time.Time
	// blockedAt and blockReason are set while the batch is blocked ([Batch.Block]).
	blockedAt   time.Time
	blockReason string
	// createdBy is the member who created the record (by hand or by import); operatorPersonID the
	// LeadKart staff person who imported it inside operator scope (ADR 0080). Exactly one is set.
	createdBy        memberid.ID
	operatorPersonID uuid.UUID
	// origin is the import and source key the batch landed from; zero for one made by hand.
	origin              bulkimport.Origin
	quantityOnHand      int64
	quantityReserved    int64
	quantityQuarantined int64
	version             int64
	createdAt           time.Time
	updatedAt           time.Time
	events              []Event
}

// New constructs a brand-new Batch with quantity_on_hand = 0 + version = 0.
// Returns ErrInvalid (wrapped) on invariant violation. Records Registered (source manual).
//
// actorID is the membership that added the batch — populates
// Registered.ActorID for the integration mapper.
//
// `now` is the explicit instant for createdAt + updatedAt + event
// timestamp. Per the clock-injection refactor (post-Wave-9), the
// aggregate carries NO temporal dependency — time flows in at every
// call site so multiple aggregates touched in one handler share the
// same instant for audit consistency.
func New(id ID, productID product.ID, tenantID tenancy.ID, actorID memberid.ID, spec Spec, now time.Time) (*Batch, error) {
	if err := validateUUID("id", id.String()); err != nil {
		return nil, err
	}
	if err := validateUUID("product_id", productID.String()); err != nil {
		return nil, err
	}
	if err := validateUUID("tenant_id", tenantID.String()); err != nil {
		return nil, err
	}
	if err := validateUUID("actor_id", actorID.String()); err != nil {
		return nil, err
	}
	bn, man, ml, err := validateSpec(spec)
	if err != nil {
		return nil, err
	}
	now = now.UTC()
	b := &Batch{
		id:                         id,
		createdBy:                  actorID,
		productID:                  productID,
		tenantID:                   tenantID,
		batchNumber:                bn,
		manufactureDate:            utcOrZero(spec.ManufactureDate),
		expiryDate:                 spec.ExpiryDate.UTC(),
		manufacturerName:           man,
		manufacturingLicenceNumber: ml,
		mrpPaise:                   spec.MRPPaise,
		purchasePricePaise:         spec.PurchasePricePaise,
		hasMRP:                     true,
		hasPurchasePrice:           true,
		quantityOnHand:             0,
		version:                    0,
		createdAt:                  now,
		updatedAt:                  now,
	}
	b.record(Registered{BatchID: id, ProductID: productID, TenantID: tenantID, ActorID: actorID, Source: SourceManual, At: now})
	return b, nil
}

// CheckSpec is the rule a new batch's printed facts must meet, the one [New] applies after its ids: it
// builds nothing, so a caller can judge a spec it will build later.
func CheckSpec(spec Spec) error {
	_, _, _, err := validateSpec(spec)
	return err
}

// validateSpec checks the printed facts and answers the batch number, manufacturer and licence, trimmed.
func validateSpec(spec Spec) (bn, man, ml string, err error) {
	bn = strings.TrimSpace(spec.BatchNumber)
	if bn == "" {
		return "", "", "", fmt.Errorf("%w: batch_number required", ErrInvalid)
	}
	// Limits are in CHARACTERS, the unit of the column CHECKs (length()); the
	// same check refuses U+0000, which a text column cannot hold.
	if err := textlimit.Chars("batch_number", bn, BatchNumberMaxLen); err != nil {
		return "", "", "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	man = strings.TrimSpace(spec.ManufacturerName)
	if man == "" {
		return "", "", "", fmt.Errorf("%w: manufacturer_name required", ErrInvalid)
	}
	if err := textlimit.Chars("manufacturer_name", man, ManufacturerNameMaxLen); err != nil {
		return "", "", "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	ml = strings.TrimSpace(spec.ManufacturingLicenceNumber)
	if ml == "" {
		return "", "", "", fmt.Errorf("%w: manufacturing_licence_number required", ErrInvalid)
	}
	if err := textlimit.Chars("manufacturing_licence_number", ml, ManufacturingLicenceMax); err != nil {
		return "", "", "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if spec.MRPPaise < 0 {
		return "", "", "", fmt.Errorf("%w: mrp_paise must be >= 0 (got %d)", ErrInvalid, spec.MRPPaise)
	}
	if spec.PurchasePricePaise < 0 {
		return "", "", "", fmt.Errorf("%w: purchase_price_paise must be >= 0 (got %d)", ErrInvalid, spec.PurchasePricePaise)
	}
	if spec.ExpiryDate.IsZero() {
		return "", "", "", fmt.Errorf("%w: expiry_date required", ErrInvalid)
	}
	if !expiry.IsMonthEnd(spec.ExpiryDate) {
		return "", "", "", fmt.Errorf("%w: expiry_date must be the last day of the printed month", ErrInvalid)
	}
	// Manufacture date is optional on every batch (owner, 2026-12-07); when given, the expiry follows it.
	if err := checkDates(spec.ManufactureDate, spec.ExpiryDate); err != nil {
		return "", "", "", err
	}
	return bn, man, ml, nil
}

// ----- Getters --------------------------------------------------------------

// ID returns the Batch's primary key.
func (b *Batch) ID() ID { return b.id }

// Origin is the import and source key the batch landed from; ok is false for a batch made by hand.
func (b *Batch) Origin() (o bulkimport.Origin, ok bool) {
	return b.origin, b.origin != bulkimport.Origin{}
}

// ProductID returns the FK to [product.Product].
func (b *Batch) ProductID() product.ID { return b.productID }

// TenantID returns the FK to [tenant.Tenant].
func (b *Batch) TenantID() tenancy.ID { return b.tenantID }

// BatchNumber returns the manufacturer-supplied batch identifier; "" only on an imported batch that
// landed without one.
func (b *Batch) BatchNumber() string { return b.batchNumber }

// HasBatchNumber reports whether the batch carries its batch number; one without it takes stock in but
// is never reserved or sold ([ErrBatchNumberMissing]).
func (b *Batch) HasBatchNumber() bool { return b.batchNumber != "" }

// Name is what a person knows the batch by: its batch number, or for an imported batch without one the
// source key it landed under (MARG's <item>|<batch>|<expiry>|<mrp>), so a refusal still names it.
func (b *Batch) Name() string {
	if b.HasBatchNumber() {
		return b.batchNumber
	}
	return b.origin.SourceKey
}

// ManufactureDate returns the date of manufacture (UTC, date-only semantics); the zero time when
// the batch has none (it is optional on every batch).
func (b *Batch) ManufactureDate() time.Time { return b.manufactureDate }

// ExpiryDate returns the date past which the batch is expired (UTC); the zero time for an
// imported batch without one ([Batch.HasExpiry]).
func (b *Batch) ExpiryDate() time.Time { return b.expiryDate }

// HasExpiry reports whether the batch has its printed expiry. A batch without one takes stock in
// but is never reserved or sold ([ErrExpiryMissing]).
func (b *Batch) HasExpiry() bool { return !b.expiryDate.IsZero() }

// CreatedBy is the member who created the batch (by hand, by a goods receipt or by import); zero
// only when LeadKart staff imported it ([Batch.OperatorPersonID]).
func (b *Batch) CreatedBy() memberid.ID { return b.createdBy }

// OperatorPersonID is the LeadKart staff person who imported the batch inside operator scope;
// uuid.Nil otherwise.
func (b *Batch) OperatorPersonID() uuid.UUID { return b.operatorPersonID }

// SupplierID returns the supplier the batch's manufacturer resolved to on import; "" when none.
func (b *Batch) SupplierID() string { return b.supplierID }

// ManufacturerName returns the manufacturer's declared name.
func (b *Batch) ManufacturerName() string { return b.manufacturerName }

// ManufacturingLicenceNumber returns the Indian manufacturing-licence
// number (Drug Licence Form 25 / 28 / 28A).
func (b *Batch) ManufacturingLicenceNumber() string { return b.manufacturingLicenceNumber }

// MRPPaise returns the Maximum Retail Price in paise (int64 minor units;
// 1 INR = 100 paise) per Stripe canon (never float), and whether the batch has one (an imported
// batch may not: its mrp is missing).
func (b *Batch) MRPPaise() (int64, bool) { return b.mrpPaise, b.hasMRP }

// PurchasePricePaise returns the actual purchase cost in paise, and whether the batch has one.
func (b *Batch) PurchasePricePaise() (int64, bool) { return b.purchasePricePaise, b.hasPurchasePrice }

// QuantityOnHand returns the current physical stock count (running total
// updated by ApplyMovement Inbound/Outbound/Adjustment).
func (b *Batch) QuantityOnHand() int64 { return b.quantityOnHand }

// QuantityReserved returns the quantity soft-committed to confirmed orders
// but not yet shipped (moved by Reservation/Release/consume). Never exceeds
// QuantityOnHand.
func (b *Batch) QuantityReserved() int64 { return b.quantityReserved }

// AvailableQuantity returns the stock free to reserve: on-hand minus
// reserved. This is the figure the reservation guard checks — the
// oversell-prevention invariant (ADR 0063 §4).
func (b *Batch) AvailableQuantity() int64 {
	return b.quantityOnHand - b.quantityReserved - b.quantityQuarantined
}

// QuantityQuarantined returns the units set apart as "Not for sale". They are
// part of QuantityOnHand and are never available to reserve or sell.
func (b *Batch) QuantityQuarantined() int64 { return b.quantityQuarantined }

// Buckets splits the batch's on-hand units into the five stock buckets, given
// whether the batch is still sellable under the company's expiry rule. The five
// always sum to on-hand: reserved + available + unsellable + quarantined.
//
//   - Reserved: held for orders.
//   - Quarantined: set apart as "Not for sale".
//   - Available: free units of a sellable batch.
//   - Unsellable: free units of a batch past the company's cut-off (not
//     quarantined yet): they must be set apart, never sold.
func (b *Batch) Buckets(sellable bool) Buckets {
	free := b.quantityOnHand - b.quantityReserved - b.quantityQuarantined
	out := Buckets{OnHand: b.quantityOnHand, Reserved: b.quantityReserved, Quarantined: b.quantityQuarantined}
	if sellable && !b.IsBlocked() {
		out.Available = free
	} else {
		out.Unsellable = free
	}
	return out
}

// Buckets is the stock split of a batch or, summed, of a product.
type Buckets struct {
	OnHand      int64
	Reserved    int64
	Available   int64
	Unsellable  int64
	Quarantined int64
}

// Add returns the bucket-wise sum.
func (a Buckets) Add(o Buckets) Buckets {
	return Buckets{
		OnHand: a.OnHand + o.OnHand, Reserved: a.Reserved + o.Reserved, Available: a.Available + o.Available,
		Unsellable: a.Unsellable + o.Unsellable, Quarantined: a.Quarantined + o.Quarantined,
	}
}

// Version returns the optimistic-concurrency token. The adapter writes
// `WHERE version = $current` + bumps to current+1 on UPDATE; mismatch
// surfaces as ErrConcurrencyConflict.
func (b *Batch) Version() int64 { return b.version }

// CreatedAt returns the creation timestamp.
func (b *Batch) CreatedAt() time.Time { return b.createdAt }

// UpdatedAt returns the most-recent mutation timestamp.
func (b *Batch) UpdatedAt() time.Time { return b.updatedAt }

// IsPastPrintedExpiry reports whether the batch's printed expiry month is over
// on the business day today. This is the legal limit; the company's own
// cut-off is the Window of the inventory app. A batch without an expiry is never past it.
func (b *Batch) IsPastPrintedExpiry(today time.Time) bool {
	return b.HasExpiry() && expiry.IsPastPrintedExpiry(b.expiryDate, today)
}

// ----- State transitions ----------------------------------------------------

// ApplyMovement mutates batch state per the given movement type +
// quantity. Bumps the optimistic-concurrency version on every successful
// call (including Reservation / Release, which move quantity_reserved
// rather than quantity_on_hand).
//
// True-hold reservation (ADR 0063 §4 — supersedes the earlier audit-only
// stance): Reservation soft-commits AVAILABLE stock to a confirmed order;
// Release returns it. Outbound/Adjustment may only touch UNRESERVED stock,
// preserving the invariant 0 <= quantity_reserved <= quantity_on_hand.
// Order fulfilment consumes a reservation as a Release + an Outbound in one
// tx (reserved−q, on-hand−q), realising the hold as a physical shipment.
//
// quantity is the magnitude:
//   - Inbound / Outbound / Reservation / Release: quantity MUST be > 0.
//   - Adjustment: quantity may be any non-zero (negative for shrinkage,
//     positive for count correction). Zero rejected.
//
// Rejections:
//   - ErrExpired              — Inbound against an expired batch.
//   - ErrInsufficientStock    — Outbound/Adjustment would drive on-hand below reserved.
//   - ErrInsufficientAvailable — Reservation exceeds available (on-hand − reserved).
//   - ErrReleaseExceedsReserved — Release exceeds currently-reserved.
//   - ErrInvalid              — bad type / zero quantity / negative on Inbound etc.
//
// Any movement that applies ends the gap [FieldOpeningStock]: the stock is counted.
//
// No domain event emitted from ApplyMovement — the StockMovement
// aggregate emits the canonical movement event. Batch just updates its
// own state inside the same tx the StockMovement insert runs under.
//
// `now` is the explicit instant for the expiry comparison + the
// updatedAt timestamp — caller threads the same value into the paired
// StockMovement.New so the ledger row + the batch row share one moment
// in audit / reconciliation queries.
func (b *Batch) ApplyMovement(movement MovementType, quantity int64, now, today time.Time) error {
	next, err := afterMovement(b, movement, quantity, today)
	if err != nil {
		return err
	}
	b.commitLevels(next, movement, now)
	return nil
}

// ReturnMovement is how units a customer sent back come in: free only when they came back saleable and the batch is
// still within its printed expiry, else set apart.
func (b *Batch) ReturnMovement(saleable bool, today time.Time) MovementType {
	if saleable && !b.IsPastPrintedExpiry(today) {
		return MovementCustomerReturn
	}
	return MovementCustomerReturnQuarantine
}

// afterMovement is the pure derivation: the levels the batch would hold once movement applies, or
// the rule it breaks. It changes nothing.
func afterMovement(b *Batch, movement MovementType, quantity int64, today time.Time) (stockLevels, error) {
	if !movement.IsValid() {
		return stockLevels{}, fmt.Errorf("%w: unknown movement type %q", ErrInvalid, movement)
	}
	if err := b.saleGap(movement); err != nil {
		return stockLevels{}, err
	}
	if b.IsBlocked() && stoppedByBlock(movement) {
		return stockLevels{}, fmt.Errorf("%w: batch %s", ErrBlocked, b.batchNumber)
	}
	printed := ""
	if b.HasExpiry() {
		printed = expiry.PrintedMonth(b.expiryDate)
	}
	return b.levels().after(movement, quantity, b.IsPastPrintedExpiry(today), printed)
}

// commitLevels stores levels derived by [Batch.afterMovement] and stamps the batch.
func (b *Batch) commitLevels(next stockLevels, movement MovementType, now time.Time) {
	b.quantityOnHand, b.quantityReserved, b.quantityQuarantined = next.onHand, next.reserved, next.quarantined
	b.openingStockPending = "" // the stock is counted now: an import's uncounted opening stock is no longer a gap
	b.commitOn(movement, now)
	b.version++
	b.updatedAt = now.UTC()
}

// ReceivePurchase takes purchased units in at their landed rate (the cost of one unit with the free units
// counted): an inbound movement ([Batch.ApplyMovement] rules), after which the batch's purchase price is
// the weighted average of the units on hand and the units that came in (moving average cost, rounded
// half up), so a second receipt at another rate is costed right. A negative rate counts as 0. Like
// ApplyMovement it records no event: the StockMovement row is the canonical movement event.
func (b *Batch) ReceivePurchase(quantity, landedRatePaise int64, now, today time.Time) error {
	before := b.quantityOnHand
	if err := b.ApplyMovement(MovementInbound, quantity, now, today); err != nil {
		return err
	}
	b.purchasePricePaise = costAfterReceipt(b.purchasePricePaise, b.hasPurchasePrice, before, max(landedRatePaise, 0), quantity)
	b.hasPurchasePrice = true
	return nil
}

// ReversePurchase takes a cancelled receipt's free units back out together with the value they came in
// at ([Batch.unblendCost]).
func (b *Batch) ReversePurchase(quantity, valuePaise int64, now time.Time) error {
	before := b.quantityOnHand
	// The sale window plays no part: a reversal is allowed past the printed expiry.
	if err := b.ApplyMovement(MovementPurchaseReversal, quantity, now, now); err != nil {
		return err
	}
	b.unblendCost(valuePaise, before)
	return nil
}

// unblendCost takes the value of units that left out of the average, so it is what it would have been
// without them. Where the stock left is worth less than that value (the units were already sold at the
// average), the average stays.
func (b *Batch) unblendCost(valuePaise, before int64) {
	left, value := b.quantityOnHand, b.purchasePricePaise*before-valuePaise
	if b.hasPurchasePrice && left > 0 && value >= 0 {
		b.purchasePricePaise = (value*2 + left) / (left * 2)
	}
}

// ReceiveRebatched takes in units moved from a wrongly recorded batch and reports whether they were
// set apart because this batch is past its printed expiry (they must not become sellable). The units
// bring the source's cost into the weighted average; an unknown source cost leaves this batch's as is.
func (b *Batch) ReceiveRebatched(quantity, cost int64, costKnown bool, now, today time.Time) (quarantined bool, err error) {
	before := b.quantityOnHand
	if err := b.ApplyMovement(MovementRebatchIn, quantity, now, today); err != nil {
		return false, err
	}
	b.blendCost(cost, costKnown, before, quantity)
	return b.quarantineIfExpired(quantity, now, today)
}

func (b *Batch) blendCost(rate int64, rateKnown bool, before, quantity int64) {
	if rateKnown {
		b.purchasePricePaise = costAfterReceipt(b.purchasePricePaise, b.hasPurchasePrice, before, rate, quantity)
		b.hasPurchasePrice = true
	}
}

func (b *Batch) quarantineIfExpired(quantity int64, now, today time.Time) (bool, error) {
	if !b.IsPastPrintedExpiry(today) {
		return false, nil
	}
	return true, b.ApplyMovement(MovementQuarantine, quantity, now, today)
}

// costAfterReceipt is the batch's cost once a receipt of quantity units at rate lands on the before
// units it held: the weighted cost, or the receipt's rate when the cost was not known (an imported
// batch without a purchase price).
func costAfterReceipt(cost int64, known bool, before, rate, quantity int64) int64 {
	if !known {
		return rate
	}
	return weightedCost(cost, before, rate, quantity)
}

// sells reports whether a movement reserves or ships units: the movements a batch without an
// expiry refuses ([ErrExpiryMissing]). A count correction, quarantine, write-off or return to
// the maker stays allowed, so imported stock without an expiry can still be counted down or
// written off (preflight M11).
func sells(movement MovementType) bool {
	return movement == MovementReservation || movement == MovementOutbound
}

// saleGap refuses a movement that sells ([sells]) from a batch missing what a sale prints: its
// batch number ([ErrBatchNumberMissing]) first, then its expiry ([ErrExpiryMissing]).
func (b *Batch) saleGap(movement MovementType) error {
	if !sells(movement) {
		return nil
	}
	return b.printedGap()
}

// printedGap is the first field a sale prints that the batch misses, as its error.
func (b *Batch) printedGap() error {
	if !b.HasBatchNumber() {
		return fmt.Errorf("%w: batch %s", ErrBatchNumberMissing, b.id)
	}
	if !b.HasExpiry() {
		return fmt.Errorf("%w: batch %s", ErrExpiryMissing, b.batchNumber)
	}
	return nil
}

// checkDates is the one rule between the two dates: when both are present, the expiry follows
// the manufacture date. Either may be absent (the zero time).
func checkDates(manufacture, expiryDate time.Time) error {
	if !manufacture.IsZero() && !expiryDate.IsZero() && !expiryDate.After(manufacture) {
		return fmt.Errorf("%w: expiry_date must be after manufacture_date", ErrInvalid)
	}
	return nil
}

// utcOrZero is t in UTC; the zero time stays zero.
func utcOrZero(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.UTC()
}

// weightedCost is the moving average cost of onHand units at cost and qty units at rate, half up.
func weightedCost(cost, onHand, rate, qty int64) int64 {
	total := onHand + qty
	return (cost*onHand*2 + rate*qty*2 + total) / (total * 2)
}

// stockLevels is the three counters a movement moves. [stockLevels.after] derives the next
// levels without touching the batch, so the movement rules are a pure function of the numbers.
type stockLevels struct{ onHand, reserved, quarantined int64 }

func (b *Batch) levels() stockLevels {
	return stockLevels{b.quantityOnHand, b.quantityReserved, b.quantityQuarantined}
}

func (l stockLevels) available() int64 { return l.onHand - l.reserved - l.quarantined }

// after is the levels once movement of quantity applies. pastExpiry says the batch is past its
// printed expiry (shown as printed); nothing leaves as a sale or shipment past it, whoever
// calls: expired stock may only be set apart, returned to the maker or written off. That also
// stops units reserved before the expiry from shipping after it.
func (l stockLevels) after(movement MovementType, quantity int64, pastExpiry bool, printed string) (stockLevels, error) {
	expired := fmt.Errorf("%w: printed expiry %s", ErrExpired, printed)
	switch movement {
	case MovementInbound:
		if quantity <= 0 {
			return l, fmt.Errorf("%w: inbound quantity must be > 0 (got %d)", ErrInvalid, quantity)
		}
		if pastExpiry {
			return l, expired
		}
		l.onHand += quantity
	case MovementOutbound:
		if quantity <= 0 {
			return l, fmt.Errorf("%w: outbound quantity must be > 0 (got %d)", ErrInvalid, quantity)
		}
		if pastExpiry {
			return l, fmt.Errorf("%w: printed expiry %s: expired stock cannot be shipped", ErrExpired, printed)
		}
		// Outbound may only ship UNRESERVED stock: reserved units are held for confirmed
		// orders and leave via consume (Release + Outbound).
		if quantity > l.available() {
			return l, fmt.Errorf("%w: requested %d, available %d (on-hand %d, reserved %d)",
				ErrInsufficientStock, quantity, l.available(), l.onHand, l.reserved)
		}
		l.onHand -= quantity
	case MovementAdjustment:
		if quantity == 0 {
			return l, fmt.Errorf("%w: adjustment quantity must be non-zero", ErrInvalid)
		}
		// Adjustment-down cannot drop on-hand below the held units.
		if l.onHand+quantity < l.reserved+l.quarantined {
			return l, fmt.Errorf("%w: adjustment would drive on-hand (%d) below reserved (%d), delta %d",
				ErrInsufficientStock, l.onHand, l.reserved, quantity)
		}
		l.onHand += quantity
	case MovementReservation:
		if quantity <= 0 {
			return l, fmt.Errorf("%w: reservation quantity must be > 0 (got %d)", ErrInvalid, quantity)
		}
		// True-hold oversell guard: cannot reserve beyond available.
		if quantity > l.available() {
			return l, fmt.Errorf("%w: requested %d, available %d (on-hand %d, reserved %d)",
				ErrInsufficientAvailable, quantity, l.available(), l.onHand, l.reserved)
		}
		l.reserved += quantity
	case MovementRelease:
		if quantity <= 0 {
			return l, fmt.Errorf("%w: release quantity must be > 0 (got %d)", ErrInvalid, quantity)
		}
		if quantity > l.reserved {
			return l, fmt.Errorf("%w: requested %d, reserved %d", ErrReleaseExceedsReserved, quantity, l.reserved)
		}
		l.reserved -= quantity
	case MovementRebatchOut, MovementRebatchIn:
		return l.afterRebatch(movement, quantity)
	default:
		return l.afterQuarantine(movement, quantity, pastExpiry, expired)
	}
	return l, nil
}

// afterRebatch moves free units out of, or into, a batch being corrected. It ignores the printed
// expiry: the label on the units was wrong, and nothing is sold or shipped by it.
func (l stockLevels) afterRebatch(movement MovementType, quantity int64) (stockLevels, error) {
	if quantity <= 0 {
		return l, fmt.Errorf("%w: %s quantity must be > 0 (got %d)", ErrInvalid, movement, quantity)
	}
	if movement == MovementRebatchIn {
		l.onHand += quantity
		return l, nil
	}
	// shortcut: only free units move; reserved and quarantined ones stay until released.
	if quantity > l.available() {
		return l, fmt.Errorf("%w: requested %d, free %d (on-hand %d, reserved %d, quarantined %d)",
			ErrInsufficientFree, quantity, l.available(), l.onHand, l.reserved, l.quarantined)
	}
	l.onHand -= quantity
	return l, nil
}

// afterQuarantine applies quarantine, release_quarantine, write_off, return_to_maker, purchase_reversal and the
// customer returns.
func (l stockLevels) afterQuarantine(movement MovementType, quantity int64, pastExpiry bool, expired error) (stockLevels, error) {
	if quantity <= 0 {
		return l, fmt.Errorf("%w: %s quantity must be > 0 (got %d)", ErrInvalid, movement, quantity)
	}
	switch movement {
	case MovementQuarantine:
		if quantity > l.available() {
			return l, fmt.Errorf("%w: requested %d, free %d (on-hand %d, reserved %d, quarantined %d)",
				ErrInsufficientFree, quantity, l.available(), l.onHand, l.reserved, l.quarantined)
		}
		l.quarantined += quantity
	case MovementReleaseQuarantine:
		if quantity > l.quarantined {
			return l, fmt.Errorf("%w: requested %d, quarantined %d", ErrInsufficientQuarantined, quantity, l.quarantined)
		}
		// Stock past its printed expiry may only stay apart, go back to the
		// maker or be written off (Rule 65(17)).
		if pastExpiry {
			return l, expired
		}
		l.quarantined -= quantity
	case MovementWriteOff, MovementReturnToMaker, MovementCustomerReturnQuarantineReversal:
		if quantity > l.quarantined {
			return l, fmt.Errorf("%w: requested %d, quarantined %d", ErrInsufficientQuarantined, quantity, l.quarantined)
		}
		l.quarantined -= quantity
		l.onHand -= quantity
	case MovementPurchaseReversal, MovementCustomerReturnReversal:
		// Only free units: reserved and quarantined ones were already used.
		if quantity > l.available() {
			return l, fmt.Errorf("%w: requested %d, available %d", ErrInsufficientStock, quantity, l.available())
		}
		l.onHand -= quantity
	case MovementCustomerReturn:
		if pastExpiry {
			return l, expired
		}
		l.onHand += quantity
	case MovementCustomerReturnQuarantine, MovementMakerReturnReversal:
		l.onHand += quantity
		l.quarantined += quantity
	default:
		return l, fmt.Errorf("%w: unknown movement type %q", ErrInvalid, movement)
	}
	return l, nil
}

// ----- Persistence DTO ------------------------------------------------------

// Snapshot is the persistence-layer projection consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID                         ID
	ProductID                  product.ID
	TenantID                   tenancy.ID
	BatchNumber                string
	ManufactureDate            time.Time
	ExpiryDate                 time.Time
	ManufacturerName           string
	ManufacturingLicenceNumber string
	// MRPPaise and PurchasePricePaise are nil when the batch has none.
	MRPPaise           *int64
	PurchasePricePaise *int64
	SupplierID         string
	// PendingMakerKey is the key of an imported maker not yet linked; "" otherwise.
	PendingMakerKey string
	// OpeningStockPending is the opening stock an import left uncounted; "" otherwise.
	OpeningStockPending string
	// CommittedAt is zero for a batch not yet reserved, sold or returned to its maker.
	CommittedAt time.Time
	// BlockedAt is zero and BlockReason "" for a batch not blocked.
	BlockedAt   time.Time
	BlockReason string
	// CreatedBy and OperatorPersonID are the author of an imported batch; both zero otherwise.
	CreatedBy        memberid.ID
	OperatorPersonID uuid.UUID
	// Origin is the import and source key the batch landed from; zero for one made by hand.
	Origin              bulkimport.Origin
	QuantityOnHand      int64
	QuantityReserved    int64
	QuantityQuarantined int64
	Version             int64
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

// UnmarshalFromDB re-hydrates a Batch from persistence. Repository-only.
// Does NOT re-validate (TDL canon). Does NOT emit events.
func UnmarshalFromDB(s Snapshot) *Batch {
	b := &Batch{
		id:                         s.ID,
		productID:                  s.ProductID,
		tenantID:                   s.TenantID,
		batchNumber:                s.BatchNumber,
		manufactureDate:            utcOrZero(s.ManufactureDate),
		expiryDate:                 utcOrZero(s.ExpiryDate),
		manufacturerName:           s.ManufacturerName,
		manufacturingLicenceNumber: s.ManufacturingLicenceNumber,
		supplierID:                 s.SupplierID,
		pendingMakerKey:            s.PendingMakerKey,
		openingStockPending:        s.OpeningStockPending,
		committedAt:                utcOrZero(s.CommittedAt),
		blockedAt:                  utcOrZero(s.BlockedAt),
		blockReason:                s.BlockReason,
		createdBy:                  s.CreatedBy,
		operatorPersonID:           s.OperatorPersonID,
		origin:                     s.Origin,
		quantityOnHand:             s.QuantityOnHand,
		quantityReserved:           s.QuantityReserved,
		quantityQuarantined:        s.QuantityQuarantined,
		version:                    s.Version,
		createdAt:                  s.CreatedAt,
		updatedAt:                  s.UpdatedAt,
	}
	if s.MRPPaise != nil {
		b.mrpPaise, b.hasMRP = *s.MRPPaise, true
	}
	if s.PurchasePricePaise != nil {
		b.purchasePricePaise, b.hasPurchasePrice = *s.PurchasePricePaise, true
	}
	return b
}

// ----- Event handling -------------------------------------------------------

// PullEvents drains the recorded domain events.
func (b *Batch) PullEvents() []Event {
	if len(b.events) == 0 {
		return nil
	}
	out := b.events
	b.events = nil
	for i, e := range out {
		if r, ok := e.(Registered); ok {
			r.OpeningQty = b.quantityOnHand // the stock it was saved with
			out[i] = r
		}
	}
	return out
}

func (b *Batch) recordEvent(e Event) {
	b.events = append(b.events, e)
}

// record records the fact that the aggregate was registered: the one thing a factory records, whatever
// path made it (design 2026-12-12 section 4.8).
func (b *Batch) record(e Registered) { b.recordEvent(e) }
