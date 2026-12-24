package platformlead

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// Refusals of the listing facts and of a purchase's request.
var (
	// ErrLimitBelowBuyers: a sale limit below the slots already held (confirmed buyers and pending purchases).
	ErrLimitBelowBuyers = errors.New("platformlead: sale limit below the purchases held")
	// ErrUnlisted: the lead is not listed; a company cannot buy it (the port answers 404, never 409).
	ErrUnlisted = errors.New("platformlead: the lead is not listed")
	// ErrSoldOut: the sale limit is reached (confirmed buyers and pending purchases hold the slots).
	ErrSoldOut = errors.New("platformlead: sold out (sale limit reached)")
	// ErrAlreadyOwned: the company holds a confirmed purchase of the lead.
	ErrAlreadyOwned = errors.New("platformlead: already owned by the company")
	// ErrPurchasePending: the company has a purchase of the lead in flight.
	ErrPurchasePending = errors.New("platformlead: a purchase of the lead is pending")
	// ErrPurchaseNotFound: the lead holds no purchase with that id (a malformed or foreign event).
	ErrPurchaseNotFound = errors.New("platformlead: purchase not found on the lead")
	// ErrPurchaseNotConfirmed: the purchase is not confirmed, so no CRM lead can have come of it.
	ErrPurchaseNotConfirmed = errors.New("platformlead: the purchase is not confirmed")
	// ErrPurchaseSettled: the purchase already ended the other way (a failed one is never confirmed, a confirmed one
	// never fails): the account's answer for a purchase is final (ruling 7), so this is a visible refusal.
	ErrPurchaseSettled = errors.New("platformlead: the purchase already ended the other way")
)

// ListingState says whether a company may see and buy the lead.
type ListingState string

// The two listing states. An unlisted lead is kept (never deleted); staff relist it.
const (
	Listed   ListingState = "listed"
	Unlisted ListingState = "unlisted"
)

// VerifiedVia is how the lead was verified.
type VerifiedVia string

// The two verification paths.
const (
	ViaCall  VerifiedVia = "call"
	ViaBatch VerifiedVia = "batch"
)

// Consent is the one question of the trimmed D9 form: who asked the lead whether LeadKart may share the details and
// when. A lead with no consent is one staff verified without asking.
type Consent struct {
	AskedBy unverifiedcontact.MembershipID
	At      time.Time
}

// Publish is what staff publish a verified lead with: the tier and the sale limit and price snapshotted from it (or
// overridden), whether the GST number was verified, how the lead was verified and the optional consent and note.
type Publish struct {
	Tier               Tier
	SaleLimit          int
	BasePricePaisa     int64
	PriceOverridePaisa *int64
	GstVerified        bool
	VerifiedVia        VerifiedVia
	Consent            *Consent
	PublicNote         string
	// DoNotContactVersion is the do-not-contact register's version the lead was verified at (the contact was not marked then): the
	// lead follows only the changes newer than it.
	DoNotContactVersion int64
	// DoNotContactOn: the number carries the mark at that version, so the lead is written unlisted for it (a mark that landed between the
	// verify and this publish).
	DoNotContactOn bool
}

// maxPublicNote bounds the note a company sees beside the lead.
const maxPublicNote = 500

// listing is the lead's marketplace facts.
type listing struct {
	state          ListingState
	saleLimit      int
	basePrice      int64
	override       *int64
	discount       VolumeDiscount
	purchaseCount  int // slots held: confirmed purchases and pending ones
	currentPrice   int64
	verifiedVia    VerifiedVia
	lastVerifiedAt time.Time
	consent        *Consent
	publicNote     string
	unlistedReason string
	version        int64

	// the last do-not-contact change of the lead's number the lead applied (the register's version, and the state it set)
	dncVersion int64
	dncOn      bool
}

// ListingSnapshot is the persistence form of the listing facts.
type ListingSnapshot struct {
	State              ListingState
	SaleLimit          int
	BasePricePaisa     int64
	PriceOverridePaisa *int64
	PurchaseCount      int
	CurrentPricePaisa  int64
	VerifiedVia        VerifiedVia
	LastVerifiedAt     time.Time
	Consent            *Consent
	PublicNote         string
	UnlistedReason     string
	Version            int64

	// DoNotContactVersion and DoNotContactOn: the last change of the number's mark the lead applied.
	DoNotContactVersion int64
	DoNotContactOn      bool
}

func newListing(p Publish, now time.Time) (listing, error) {
	switch {
	case !p.Tier.IsValid():
		return listing{}, fmt.Errorf("%w: tier %q", ErrInvalid, p.Tier)
	case p.SaleLimit < 1:
		return listing{}, fmt.Errorf("%w: sale limit must be at least 1", ErrInvalid)
	case p.BasePricePaisa < 0 || (p.PriceOverridePaisa != nil && *p.PriceOverridePaisa < 0):
		return listing{}, fmt.Errorf("%w: a price must not be negative", ErrInvalid)
	case p.VerifiedVia != ViaCall && p.VerifiedVia != ViaBatch:
		return listing{}, fmt.Errorf("%w: verified via %q", ErrInvalid, p.VerifiedVia)
	case len(p.PublicNote) > maxPublicNote:
		return listing{}, fmt.Errorf("%w: public note over %d characters", ErrInvalid, maxPublicNote)
	}
	if p.Consent != nil {
		if err := validateUUID("consent asked by", p.Consent.AskedBy.String()); err != nil {
			return listing{}, err
		}
	}
	li := listing{
		discount: DefaultVolumeDiscount,
		state:    Listed, saleLimit: p.SaleLimit, basePrice: p.BasePricePaisa, override: cloneInt64(p.PriceOverridePaisa),
		verifiedVia: p.VerifiedVia, lastVerifiedAt: now, consent: p.Consent, publicNote: strings.TrimSpace(p.PublicNote), version: 1,
		dncVersion: p.DoNotContactVersion,
	}
	if p.DoNotContactOn {
		li.state, li.unlistedReason, li.dncOn = Unlisted, UnlistedForDoNotContact, true
	}
	li.currentPrice = li.priceFor(0)
	return li, nil
}

func listingFromSnapshot(s ListingSnapshot) listing {
	return listing{
		discount: DefaultVolumeDiscount,
		state:    s.State, saleLimit: s.SaleLimit, basePrice: s.BasePricePaisa, override: cloneInt64(s.PriceOverridePaisa),
		purchaseCount: s.PurchaseCount, currentPrice: s.CurrentPricePaisa, verifiedVia: s.VerifiedVia,
		lastVerifiedAt: s.LastVerifiedAt, consent: s.Consent, publicNote: s.PublicNote, unlistedReason: s.UnlistedReason, version: s.Version,
		dncVersion: s.DoNotContactVersion, dncOn: s.DoNotContactOn,
	}
}

// priceFor is the price the next buyer pays when buyers already hold slots: the price override, else the base, less the
// volume discount (ADR 0065; no package discount yet).
func (li listing) priceFor(buyers int) int64 {
	base := li.basePrice
	if li.override != nil {
		base = *li.override
	}
	return ComputePurchasePricePaisa(base, buyers, li.discount, 0)
}

// PriceBy gives the lead the volume rule staff set; the repository calls it on a lead it loads to change. The stored price
// follows at the lead's next purchase or listing change.
//
// shortcut: a changed rule reprices no lead by itself; add a repricing job if staff need it at once.
func (l *PlatformLead) PriceBy(rule VolumeDiscount) { l.listing.discount = rule }

func cloneInt64(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// ----- Getters ----------------------------------------------------------------

// Listing is the lead's marketplace facts as persisted (the repository's input).
func (l *PlatformLead) Listing() ListingSnapshot {
	li := l.listing
	return ListingSnapshot{
		State: li.state, SaleLimit: li.saleLimit, BasePricePaisa: li.basePrice, PriceOverridePaisa: cloneInt64(li.override),
		PurchaseCount: li.purchaseCount, CurrentPricePaisa: li.currentPrice, VerifiedVia: li.verifiedVia,
		LastVerifiedAt: li.lastVerifiedAt, Consent: li.consent, PublicNote: li.publicNote, UnlistedReason: li.unlistedReason, Version: li.version,
		DoNotContactVersion: li.dncVersion, DoNotContactOn: li.dncOn,
	}
}

// ListingState is listed or unlisted.
func (l *PlatformLead) ListingState() ListingState { return l.listing.state }

// SaleLimit is the number of companies that may buy the lead.
func (l *PlatformLead) SaleLimit() int { return l.listing.saleLimit }

// PurchaseCount is the slots held: confirmed purchases and pending ones.
func (l *PlatformLead) PurchaseCount() int { return l.listing.purchaseCount }

// CurrentPricePaisa is the list price of the next purchase: the volume-discounted price at the current count.
func (l *PlatformLead) CurrentPricePaisa() int64 { return l.listing.currentPrice }

// IsAvailable reports whether a company may still buy: listed, with a slot left.
func (l *PlatformLead) IsAvailable() bool {
	return l.listing.state == Listed && l.listing.purchaseCount < l.listing.saleLimit
}

// OrderValueRank is the order-value band as a sortable rank: Below5000 1, Upto25000 2, Upto50000 3, Above50000 4.
func (l *PlatformLead) OrderValueRank() int {
	switch l.form.OrderValue() {
	case leadform.OrderValueBelow5000:
		return 1
	case leadform.OrderValueUpto25000:
		return 2
	case leadform.OrderValueUpto50000:
		return 3
	case leadform.OrderValueAbove50000:
		return 4
	}
	return 0
}

// SearchTokens are the words of the lower-cased city, district, state and each product range ("Navi Mumbai" gives navi and
// mumbai, "Anti-Diabetic" anti and diabetic), de-duplicated and sorted: what the browse search matches. Only fields the
// card shows are here.
func (l *PlatformLead) SearchTokens() []string {
	var out []string
	for _, s := range append([]string{l.form.City(), l.form.District(), l.form.State()}, l.form.ProductRanges()...) {
		out = append(out, SearchWords(s)...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// SearchWords cuts a value or a search into lower-cased words of letters and digits; every other character, hyphens
// included, separates. The lead's tokens and the browse query both use it, so the two sides cut alike.
func SearchWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// ----- Listing changes (each records a ListingChangedEvent) ----------------------

// What a listing change says it did (the `what` of platform.lead_listing_changed.v1).
const (
	ChangedGst        = "gst_verified"
	ChangedTier       = "tier"
	ChangedPrice      = "price_override"
	ChangedNote       = "public_note"
	ChangedUnlisted   = "unlisted"
	ChangedRelisted   = "relisted"
	ChangedReverified = "reverified"
)

// RecordGstCheck records the result of the GST check.
func (l *PlatformLead) RecordGstCheck(v bool, now time.Time) {
	l.gstVerified = v
	l.listingChanged(ChangedGst, "", now)
}

// ChangeTier moves the lead to another tier with the sale limit and base price it carries; the limit may not fall
// below the slots already held.
func (l *PlatformLead) ChangeTier(tier Tier, saleLimit int, basePricePaisa int64, now time.Time) error {
	switch {
	case !tier.IsValid():
		return fmt.Errorf("%w: tier %q", ErrInvalid, tier)
	case saleLimit < 1 || basePricePaisa < 0:
		return fmt.Errorf("%w: sale limit at least 1 and a price not negative", ErrInvalid)
	case saleLimit < l.listing.purchaseCount:
		return ErrLimitBelowBuyers
	}
	l.tier, l.listing.saleLimit, l.listing.basePrice = tier, saleLimit, basePricePaisa
	l.listingChanged(ChangedTier, "", now)
	return nil
}

// OverridePrice sets (or, with nil, clears) the price staff set for this lead against its tier's base.
func (l *PlatformLead) OverridePrice(p *int64, now time.Time) error {
	if p != nil && *p < 0 {
		return fmt.Errorf("%w: a price must not be negative", ErrInvalid)
	}
	l.listing.override = cloneInt64(p)
	l.listingChanged(ChangedPrice, "", now)
	return nil
}

// WriteNoteForBuyers sets the note a company sees beside the lead.
func (l *PlatformLead) WriteNoteForBuyers(note string, now time.Time) error {
	note = strings.TrimSpace(note)
	if len(note) > maxPublicNote {
		return fmt.Errorf("%w: public note over %d characters", ErrInvalid, maxPublicNote)
	}
	l.listing.publicNote = note
	l.listingChanged(ChangedNote, "", now)
	return nil
}

// Unlist takes the lead off the marketplace with the reason staff gave. The lead and its purchases are kept; a company
// that owns it still sees it. Unlisting an unlisted lead changes nothing.
func (l *PlatformLead) Unlist(reason string, now time.Time) error {
	reason = strings.TrimSpace(reason)
	if reason == "" || len(reason) > maxPublicNote {
		return fmt.Errorf("%w: a reason of 1 to %d characters is required", ErrInvalid, maxPublicNote)
	}
	if l.listing.state == Unlisted {
		return nil
	}
	l.listing.state, l.listing.unlistedReason = Unlisted, reason
	l.listingChanged(ChangedUnlisted, reason, now)
	return nil
}

// Relist puts an unlisted lead back on the marketplace. Relisting a listed lead changes nothing.
func (l *PlatformLead) Relist(now time.Time) {
	if l.listing.state == Listed {
		return
	}
	l.listing.state, l.listing.unlistedReason = Listed, ""
	l.listingChanged(ChangedRelisted, "", now)
}

// Reverify records that staff verified the lead again, with the consent they asked this time (nil: none).
func (l *PlatformLead) Reverify(consent *Consent, now time.Time) error {
	if consent != nil {
		if err := validateUUID("consent asked by", consent.AskedBy.String()); err != nil {
			return err
		}
	}
	l.listing.consent, l.listing.lastVerifiedAt = consent, now
	l.listingChanged(ChangedReverified, "", now)
	return nil
}

// listingChanged bumps the version and the price, and records the fact.
func (l *PlatformLead) listingChanged(what, reason string, now time.Time) {
	l.listing.currentPrice = l.listing.priceFor(l.listing.purchaseCount)
	l.listing.version++
	l.recordEvent(ListingChangedEvent{PlatformLeadID: l.id, What: what, Reason: reason, At: now})
}

// ListingChangedEvent records a change of the lead's listing facts (platform.lead_listing_changed.v1).
type ListingChangedEvent struct {
	PlatformLeadID ID
	What           string
	Reason         string
	At             time.Time
}

func (ListingChangedEvent) isPlatformLeadEvent() {}

// UnlistedForDoNotContact is the reason a lead carries when its number's do-not-contact mark takes it off the marketplace.
const UnlistedForDoNotContact = "do_not_contact"

// FollowDoNotContact applies a change of the lead's number's do-not-contact mark, given the register's version after it. The
// lead applies a change only when its version is newer than the last one it applied, so a late, repeated or out-of-order
// delivery changes nothing (a stale "on" after a newer "off" never unlists the lead). Turning the mark on takes a listed lead off the
// marketplace; turning it off lists nothing (a person relists, and relisting refuses while [PlatformLead.DoNotContactOn]). It
// answers whether the change was newer, which is whether the row needs writing.
func (l *PlatformLead) FollowDoNotContact(version int64, on bool, now time.Time) (applied bool, err error) {
	if version <= l.listing.dncVersion {
		return false, nil
	}
	l.listing.dncVersion, l.listing.dncOn = version, on
	if on {
		return true, l.Unlist(UnlistedForDoNotContact, now)
	}
	return true, nil
}

// DoNotContactOn reports whether the lead's own record of its number's mark is on: the last change it applied turned it on.
func (l *PlatformLead) DoNotContactOn() bool { return l.listing.dncOn }

// ErrExists says the lead is already stored, by its id or by the contact it was published from (a contact publishes once). A
// publish that meets it is a replay and does nothing.
var ErrExists = errors.New("platformlead: already published")

// The bounds of what staff publish a lead with.
const (
	// MaxSaleLimit is the most companies one lead may be sold to.
	MaxSaleLimit = 50
	// MaxPricePaisa is the highest base price staff may set by hand (₹100,000).
	MaxPricePaisa = 10_000_000
)

// CheckPublishInput refuses what staff typed when they published a lead: a tier outside the closed set, a sale limit outside
// 1..[MaxSaleLimit] and a price override outside 0..[MaxPricePaisa]. Each refusal names its field (a fieldcheck error matching
// [ErrInvalid]) so the port answers errors[field] = [code]. A nil limit or override is "the tier's own".
func CheckPublishInput(tier Tier, saleLimit *int, override *int64) error {
	if !tier.IsValid() {
		return fieldcheck.Invalid(ErrInvalid, "tier", "invalid_tier", "tier %q is not offered", tier)
	}
	if saleLimit != nil && (*saleLimit < 1 || *saleLimit > MaxSaleLimit) {
		return fieldcheck.Invalid(ErrInvalid, "sale_limit", "invalid_sale_limit", "sale_limit must be 1 to %d", MaxSaleLimit)
	}
	if override != nil && (*override < 0 || *override > MaxPricePaisa) {
		return fieldcheck.Invalid(ErrInvalid, "price_override_paisa", "invalid_price", "price_override_paisa must be 0 to %d", MaxPricePaisa)
	}
	return nil
}
