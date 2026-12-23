package platformlead_test

import (
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead/platformleadtest"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/stretchr/testify/require"
	"slices"
	"testing"
	"time"
)

var (
	leadID     = platformlead.ID("01900000-0000-7000-8000-000000000020")
	contactID  = unverifiedcontact.ID("01900000-0000-7000-8000-000000000010")
	tenantA    = platformlead.TenantID("01900000-0000-7000-8000-000000000200")
	tenantB    = platformlead.TenantID("01900000-0000-7000-8000-000000000201")
	memberA    = unverifiedcontact.MembershipID("01900000-0000-7000-8000-000000000301")
	agentID    = unverifiedcontact.MembershipID("01900000-0000-7000-8000-000000000001")
	memberB    = unverifiedcontact.MembershipID("01900000-0000-7000-8000-000000000302")
	purchaseP1 = platformlead.PurchaseID("01900000-0000-7000-8000-000000000400")
	purchaseP2 = platformlead.PurchaseID("01900000-0000-7000-8000-000000000401")
	now        = time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
)

func sampleForm(t *testing.T) leadform.Form {
	t.Helper()
	f, err := leadform.New(leadform.Input{
		ContactName:    "Acme Pharma",
		MobileE164:     "+919876543210",
		Pincode:        "411001",
		City:           "Pune",
		District:       "Pune",
		State:          "Maharashtra",
		HasGst:         false,
		HasPan:         false,
		BusinessType:   leadform.BusinessTypePCD,
		MedicineSystem: leadform.MedicineSystemAllopathic,
		OrderValue:     leadform.OrderValueUpto25000,
		BuyTimeline:    leadform.BuyTimelineWithin15Days,
	})
	if err != nil {
		t.Fatalf("sample form: %v", err)
	}
	return f
}

func newLead(t *testing.T) *platformlead.PlatformLead {
	t.Helper()
	l, err := platformlead.NewFromUnverifiedContact(leadID, contactID, sampleForm(t), agentID, platformleadtest.Publish(), now)
	if err != nil {
		t.Fatalf("new lead: %v", err)
	}
	l.PullEvents()
	return l
}

func TestNewFromUnverifiedContact_HappyPath(t *testing.T) {
	t.Parallel()
	l, err := platformlead.NewFromUnverifiedContact(leadID, contactID, sampleForm(t), agentID, platformleadtest.Publish(), now)
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if l.Tier() != platformlead.TierStandard || l.SaleLimit() != 6 || l.CurrentPricePaisa() != 50000 {
		t.Errorf("tier %q limit %d price %d, want standard 6 50000", l.Tier(), l.SaleLimit(), l.CurrentPricePaisa())
	}
	if !l.IsAvailable() || l.PurchaseCount() != 0 || l.ListingState() != platformlead.Listed {
		t.Errorf("fresh lead: available %v count %d state %q", l.IsAvailable(), l.PurchaseCount(), l.ListingState())
	}
	evs := l.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("expected 1 event, got %d", len(evs))
	}
	if _, ok := evs[0].(platformlead.VerifiedEvent); !ok {
		t.Errorf("expected VerifiedEvent, got %T", evs[0])
	}
}

func TestPublish_RefusesWhatIsNotAListing(t *testing.T) {
	t.Parallel()
	cases := map[string]func(p *platformlead.Publish){
		"tier":         func(p *platformlead.Publish) { p.Tier = "gold" },
		"limit":        func(p *platformlead.Publish) { p.SaleLimit = 0 },
		"price":        func(p *platformlead.Publish) { p.BasePricePaisa = -1 },
		"verified via": func(p *platformlead.Publish) { p.VerifiedVia = "" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := platformleadtest.Publish()
			mutate(&p)
			_, err := platformlead.NewFromUnverifiedContact(leadID, contactID, sampleForm(t), agentID, p, now)
			if !errors.Is(err, platformlead.ErrInvalid) {
				t.Errorf("expected ErrInvalid, got %v", err)
			}
		})
	}
}

func TestRequestPurchase_HoldsASlot(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	if err := l.RequestPurchase(purchaseP1, tenantA, memberA, now); err != nil {
		t.Fatalf("request: %v", err)
	}
	if l.PurchaseCount() != 1 {
		t.Errorf("PurchaseCount = %d, want 1 (a pending purchase holds a slot)", l.PurchaseCount())
	}
	p, ok := l.Purchase(purchaseP1)
	if !ok || p.State() != platformlead.PurchasePending || p.ListPricePaisa() != 50000 || p.AmountPaisa() != nil {
		t.Fatalf("purchase = %+v", p)
	}
	if l.CurrentPricePaisa() != 47500 {
		t.Errorf("next price = %d, want 47500 (5%% volume discount)", l.CurrentPricePaisa())
	}
	if n := len(l.PullNewPurchases()); n != 1 {
		t.Errorf("new purchases = %d, want 1", n)
	}
	evs := l.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("events = %d, want 1", len(evs))
	}
	if _, ok := evs[0].(platformlead.PurchaseRequestedEvent); !ok {
		t.Errorf("event = %T, want PurchaseRequestedEvent", evs[0])
	}
}

func TestRequestPurchase_RefusesPendingAndOwned(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	if err := l.RequestPurchase(purchaseP1, tenantA, memberA, now); err != nil {
		t.Fatal(err)
	}
	if err := l.RequestPurchase(purchaseP2, tenantA, memberA, now); !errors.Is(err, platformlead.ErrPurchasePending) {
		t.Errorf("second request while pending: %v, want ErrPurchasePending", err)
	}
	if _, err := l.ConfirmPurchase(purchaseP1, "complimentary", 0, now); err != nil {
		t.Fatal(err)
	}
	if err := l.RequestPurchase(purchaseP2, tenantA, memberA, now); !errors.Is(err, platformlead.ErrAlreadyOwned) {
		t.Errorf("request after confirm: %v, want ErrAlreadyOwned", err)
	}
	if l.PurchaseCount() != 1 {
		t.Errorf("PurchaseCount = %d, want 1", l.PurchaseCount())
	}
}

func TestRequestPurchase_SoldOutCountsPendingSlots(t *testing.T) {
	t.Parallel()
	p := platformleadtest.Publish()
	p.SaleLimit = 1
	l, _ := platformlead.NewFromUnverifiedContact(leadID, contactID, sampleForm(t), agentID, p, now)
	if err := l.RequestPurchase(purchaseP1, tenantA, memberA, now); err != nil {
		t.Fatal(err)
	}
	if l.IsAvailable() {
		t.Error("a lead whose last slot is pending must not be available")
	}
	if err := l.RequestPurchase(purchaseP2, tenantB, memberB, now); !errors.Is(err, platformlead.ErrSoldOut) {
		t.Errorf("request on a sold out lead: %v, want ErrSoldOut", err)
	}
}

func TestRequestPurchase_UnlistedIsRefused(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	if err := l.Unlist("duplicate of another lead", now); err != nil {
		t.Fatal(err)
	}
	if err := l.RequestPurchase(purchaseP1, tenantA, memberA, now); !errors.Is(err, platformlead.ErrUnlisted) {
		t.Errorf("request on an unlisted lead: %v, want ErrUnlisted", err)
	}
}

func TestFailPurchase_ReleasesTheSlot(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	mustDo(t, l.RequestPurchase(purchaseP1, tenantA, memberA, now))
	changed, err := l.FailPurchase(purchaseP1, "allowance_exhausted", now)
	if err != nil || !changed {
		t.Fatalf("fail: changed=%v err=%v", changed, err)
	}
	if l.PurchaseCount() != 0 || l.CurrentPricePaisa() != 50000 {
		t.Errorf("count %d price %d, want 0 and 50000 (slot and price back)", l.PurchaseCount(), l.CurrentPricePaisa())
	}
	// A failed purchase does not block the company's next request.
	if err := l.RequestPurchase(purchaseP2, tenantA, memberA, now); err != nil {
		t.Errorf("request after a failed purchase: %v", err)
	}
}

func TestConfirmAndFail_RepeatIsANoOpOppositeIsAnError(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	mustDo(t, l.RequestPurchase(purchaseP1, tenantA, memberA, now))
	mustDo(t, l.RequestPurchase(purchaseP2, tenantB, memberB, now))
	if c, err := l.ConfirmPurchase(purchaseP1, "paid", 100, now); err != nil || !c {
		t.Fatalf("confirm: %v %v", c, err)
	}
	if c, err := l.ConfirmPurchase(purchaseP1, "paid", 100, now); err != nil || c {
		t.Errorf("repeat confirm: changed=%v err=%v, want a no-op", c, err)
	}
	if _, err := l.FailPurchase(purchaseP1, "late", now); !errors.Is(err, platformlead.ErrPurchaseSettled) {
		t.Errorf("fail a confirmed purchase: %v, want ErrPurchaseSettled", err)
	}
	if c, err := l.FailPurchase(purchaseP2, "x", now); err != nil || !c {
		t.Fatalf("fail: %v %v", c, err)
	}
	if c, err := l.FailPurchase(purchaseP2, "x", now); err != nil || c {
		t.Errorf("repeat fail: changed=%v err=%v, want a no-op", c, err)
	}
	if _, err := l.ConfirmPurchase(purchaseP2, "paid", 100, now); !errors.Is(err, platformlead.ErrPurchaseSettled) {
		t.Errorf("confirm a failed purchase: %v, want ErrPurchaseSettled", err)
	}
	if _, err := l.ConfirmPurchase("01900000-0000-7000-8000-0000000009ff", "paid", 1, now); !errors.Is(err, platformlead.ErrPurchaseNotFound) {
		t.Errorf("confirm an unknown purchase: %v, want ErrPurchaseNotFound", err)
	}
}

func TestChangeTier_RefusesLimitBelowBuyers(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	mustDo(t, l.RequestPurchase(purchaseP1, tenantA, memberA, now))
	mustDo(t, l.RequestPurchase(purchaseP2, tenantB, memberB, now))
	if err := l.ChangeTier(platformlead.TierPremium, 1, 200000, now); !errors.Is(err, platformlead.ErrLimitBelowBuyers) {
		t.Errorf("limit below the slots held: %v, want ErrLimitBelowBuyers", err)
	}
	if err := l.ChangeTier(platformlead.TierPremium, 2, 200000, now); err != nil {
		t.Errorf("limit equal to the slots held: %v", err)
	}
	if l.Tier() != platformlead.TierPremium || l.SaleLimit() != 2 {
		t.Errorf("tier %q limit %d", l.Tier(), l.SaleLimit())
	}
}

func TestUnlistRelist(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	if err := l.Unlist("  ", now); !errors.Is(err, platformlead.ErrInvalid) {
		t.Errorf("unlist without a reason: %v, want ErrInvalid", err)
	}
	if err := l.Unlist("wrong number", now); err != nil {
		t.Fatal(err)
	}
	if l.IsAvailable() || l.ListingState() != platformlead.Unlisted {
		t.Error("an unlisted lead must not be available")
	}
	l.PullEvents()
	if err := l.Unlist("again", now); err != nil || len(l.PullEvents()) != 0 {
		t.Error("unlisting an unlisted lead must change nothing")
	}
	l.Relist(now)
	if !l.IsAvailable() {
		t.Error("a relisted lead is available again")
	}
}

func TestCurrentPrice_FollowsPurchaseCountAndOverride(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	o := int64(80000)
	if err := l.OverridePrice(&o, now); err != nil {
		t.Fatal(err)
	}
	if l.CurrentPricePaisa() != 80000 {
		t.Errorf("price = %d, want the override 80000", l.CurrentPricePaisa())
	}
	mustDo(t, l.RequestPurchase(purchaseP1, tenantA, memberA, now))
	if l.CurrentPricePaisa() != 76000 {
		t.Errorf("price = %d, want 76000 (override less 5%%)", l.CurrentPricePaisa())
	}
	if err := l.OverridePrice(nil, now); err != nil || l.CurrentPricePaisa() != 47500 {
		t.Errorf("override cleared: price %d err %v, want 47500", l.CurrentPricePaisa(), err)
	}
}

func TestSearchTokensAndOrderValueRank(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	got := l.SearchTokens()
	want := []string{"maharashtra", "pune"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("tokens = %v, want %v", got, want)
	}
	if l.OrderValueRank() != 2 {
		t.Errorf("rank = %d, want 2 (up to 25000)", l.OrderValueRank())
	}
}

func TestUnmarshalFromDB_RoundTrip(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	mustDo(t, l.RequestPurchase(purchaseP1, tenantA, memberA, now))
	snap := platformlead.Snapshot{
		ID: leadID, SourceContactID: contactID, Form: sampleForm(t), Tier: platformlead.TierPriority,
		Listing: l.Listing(), Purchases: l.Purchases(), VerifiedAt: now, VerifiedByMembershipID: agentID, CreatedAt: now,
	}
	got := platformlead.UnmarshalFromDB(snap)
	if got.Tier() != platformlead.TierPriority || got.PurchaseCount() != 1 || !platformleadtest.HasBuyer(got, tenantA) {
		t.Errorf("round trip: tier %q count %d", got.Tier(), got.PurchaseCount())
	}
}

func TestPullEvents_DrainsAndClears(t *testing.T) {
	t.Parallel()
	l, _ := platformlead.NewFromUnverifiedContact(leadID, contactID, sampleForm(t), agentID, platformleadtest.Publish(), now)
	if first := l.PullEvents(); len(first) != 1 {
		t.Fatalf("first PullEvents = %d, want 1", len(first))
	}
	if second := l.PullEvents(); second != nil {
		t.Errorf("second PullEvents = %v, want nil", second)
	}
}

func TestComputePurchasePricePaisa_ZeroBaseIsZero(t *testing.T) {
	t.Parallel()
	if got := platformlead.ComputePurchasePricePaisa(0, 3, 0); got != 0 {
		t.Errorf("zero base = %d, want 0", got)
	}
}

func TestMaskName(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, in, want string }{
		{"empty", "", ""},
		{"blanks only", "   ", ""},
		{"one word", "Acme", "A***"},
		{"one trade word", "Pharma", "Pharma"},
		{"a person", "Ramesh Sharma", "R*** S***"},
		{"three person words", "Anil Kumar Gupta", "A*** K*** G***"},
		{"lower case person", "ramesh kumar sharma", "r*** k*** s***"},
		{"trade words kept", "Ramesh Medical Stores", "R*** Medical Stores"},
		{"trade words in any case", "RAMESH MEDICAL STORES", "R*** MEDICAL STORES"},
		{"a trade word first", "Medical Hall Sharma", "Medical Hall S***"},
		{"a name word between trade words", "Shree Ganesh Pharma", "S*** G*** Pharma"},
		{"a surname that is a trade word stays readable", "Anil House", "A*** House"},
		{"not on the list: Sons is a name", "Ramesh & Sons", "R*** & S***"},
		{"not on the list: Hospital", "City Hospital", "C*** H***"},
		{"initials", "R K Sharma", "R*** K*** S***"},
		{"title Dr", "Dr Ramesh Sharma", "D*** R*** S***"},
		{"title M/s", "M/s Ramesh Medical", "M*** R*** Medical"},
		{"double and odd spaces", "Ramesh   Sharma\tMedical ", "R*** S*** Medical"},
		{"trailing punctuation on a trade word", "Ramesh Medical, Pune", "R*** Medical, P***"},
		{"devanagari", "रमेश शर्मा मेडिकल", "र*** श*** म***"},
		{"devanagari with a latin trade word", "रमेश Medical Stores", "र*** Medical Stores"},
		{"a digit word", "24x7 Pharmacy", "2*** Pharmacy"},
		{"symbols alone", "A - B", "A*** - B***"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := platformlead.MaskName(tc.in); got != tc.want {
				t.Errorf("MaskName(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestMaskPincode(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"411001": "411***", "41100": "***", "": "***", "41100a": "***"} {
		if got := platformlead.MaskPincode(in); got != want {
			t.Errorf("MaskPincode(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNewFromUnverifiedContact_RejectsZeroFields(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		id        platformlead.ID
		contactID unverifiedcontact.ID
		agentID   unverifiedcontact.MembershipID
	}{
		{"empty id", "", contactID, agentID},
		{"empty contact id", leadID, "", agentID},
		{"empty agent id", leadID, contactID, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := platformlead.NewFromUnverifiedContact(tc.id, tc.contactID, sampleForm(t), tc.agentID, platformleadtest.Publish(), now)
			if !errors.Is(err, platformlead.ErrInvalid) {
				t.Errorf("expected ErrInvalid, got %v", err)
			}
		})
	}
}

func TestNewFromUnverifiedContact_RejectsZeroNow(t *testing.T) {
	t.Parallel()
	_, err := platformlead.NewFromUnverifiedContact(leadID, contactID, sampleForm(t), agentID, platformleadtest.Publish(), time.Time{})
	if !errors.Is(err, platformlead.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got %v", err)
	}
}

func TestNewFromUnverifiedContact_RejectsEmptyContactName(t *testing.T) {
	t.Parallel()
	// Build an invalid-form fixture via UnmarshalFromDB to bypass
	// leadform.New's own ctor validation; the platformlead ctor must reject it.
	emptyForm := leadform.UnmarshalFromDB(leadform.Input{
		ContactName: "   ", // whitespace-only fails the TrimSpace check
		MobileE164:  "+919876543210",
	})
	_, err := platformlead.NewFromUnverifiedContact(leadID, contactID, emptyForm, agentID, platformleadtest.Publish(), now)
	if !errors.Is(err, platformlead.ErrInvalid) {
		t.Errorf("expected ErrInvalid for empty ContactName, got %v", err)
	}
}

func TestComputePurchasePricePaisa(t *testing.T) {
	t.Parallel()
	base := int64(100000)
	cases := []struct {
		name        string
		prior       int
		packageBps  int
		wantAtMost  int64
		wantAtLeast int64
	}{
		{"first buyer no discount", 0, 0, base, base},
		{"second buyer 5pct off", 1, 0, 95000, 95000},
		{"volume capped at 30pct", 10, 0, 70000, 70000},
		{"package discount stacks", 1, 1000, 85000, 85000}, // 5% volume + 10% package
		{"total capped at 50pct", 20, 4000, 50000, 50000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := platformlead.ComputePurchasePricePaisa(base, tc.prior, tc.packageBps)
			if got > tc.wantAtMost || got < tc.wantAtLeast {
				t.Errorf("price = %d, want in [%d, %d]", got, tc.wantAtLeast, tc.wantAtMost)
			}
		})
	}
}

func mustDo(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
}

// A search token is a word of a searchable value, so any word of "Navi Mumbai" or "Anti-Diabetic" finds the lead; the
// words are cut the way the browse query is cut (SearchWords).
func TestSearchTokens_AreTheWordsOfEachValue(t *testing.T) {
	t.Parallel()
	f, err := leadform.New(leadform.Input{
		ContactName: "Acme Pharma", MobileE164: "+919876543210", Pincode: "400703", City: "Navi Mumbai", District: "Thane",
		State: "Maharashtra", BusinessType: leadform.BusinessTypePCD, MedicineSystem: leadform.MedicineSystemAllopathic,
		OrderValue: leadform.OrderValueUpto25000, BuyTimeline: leadform.BuyTimelineWithin15Days,
		ProductRanges: []string{"Anti-Diabetic", "Cardiac"},
	})
	if err != nil {
		t.Fatalf("form: %v", err)
	}
	l, err := platformlead.NewFromUnverifiedContact(leadID, contactID, f, agentID, platformleadtest.Publish(), now)
	if err != nil {
		t.Fatalf("new lead: %v", err)
	}
	want := []string{"anti", "cardiac", "diabetic", "maharashtra", "mumbai", "navi", "thane"}
	if got := l.SearchTokens(); !slices.Equal(got, want) {
		t.Errorf("tokens = %v, want %v", got, want)
	}
	if got := platformlead.SearchWords(" Anti-Diabetic, navi  MUMBAI! "); !slices.Equal(got, []string{"anti", "diabetic", "navi", "mumbai"}) {
		t.Errorf("words = %v", got)
	}
}

func TestFollowDoNotContact_AppliesOnlyNewerVersions(t *testing.T) {
	t.Parallel()
	t.Run("on unlists; a newer off lists nothing; a stale on after the newer off does nothing", func(t *testing.T) {
		t.Parallel()
		l := newLead(t)
		if applied, err := l.FollowDoNotContact(1, true, now); err != nil || !applied || l.ListingState() != platformlead.Unlisted || !l.DoNotContactOn() {
			t.Fatalf("on v1: applied %v, state %s, own mark %v, err %v; want applied, unlisted, on", applied, l.ListingState(), l.DoNotContactOn(), err)
		}
		l.Relist(now) // a person relists (Task 15 will refuse it while the lead's own mark is on)
		if applied, err := l.FollowDoNotContact(2, false, now); err != nil || !applied || l.DoNotContactOn() || l.ListingState() != platformlead.Listed {
			t.Fatalf("off v2: applied %v, state %s, own mark %v, err %v; want applied, still listed, off", applied, l.ListingState(), l.DoNotContactOn(), err)
		}
		// the first "on" delivered again, late: version 1 is older than the 2 the lead applied
		if applied, err := l.FollowDoNotContact(1, true, now); err != nil || applied || l.ListingState() != platformlead.Listed || l.DoNotContactOn() {
			t.Errorf("stale on v1: applied %v, state %s, own mark %v, err %v; want nothing changed", applied, l.ListingState(), l.DoNotContactOn(), err)
		}
	})
	t.Run("two events out of order end where the newest says", func(t *testing.T) {
		t.Parallel()
		l := newLead(t)
		// off v2 arrives before on v1
		if _, err := l.FollowDoNotContact(2, false, now); err != nil {
			t.Fatal(err)
		}
		if applied, err := l.FollowDoNotContact(1, true, now); err != nil || applied {
			t.Fatalf("on v1 after off v2: applied %v, err %v; want ignored", applied, err)
		}
		if l.ListingState() != platformlead.Listed || l.DoNotContactOn() {
			t.Errorf("state %s, own mark %v; want listed and off (the newest change is the off)", l.ListingState(), l.DoNotContactOn())
		}
	})
	t.Run("the same version twice is applied once", func(t *testing.T) {
		t.Parallel()
		l := newLead(t)
		if applied, _ := l.FollowDoNotContact(3, true, now); !applied {
			t.Fatal("first delivery not applied")
		}
		l.PullEvents()
		if applied, err := l.FollowDoNotContact(3, true, now); err != nil || applied || len(l.PullEvents()) != 0 {
			t.Errorf("replay: applied %v, err %v; want nothing applied and no event", applied, err)
		}
	})
	t.Run("a lead published at version 4 ignores the changes up to 4", func(t *testing.T) {
		t.Parallel()
		pub := platformleadtest.Publish()
		pub.DoNotContactVersion = 4
		l, err := platformlead.NewFromUnverifiedContact(leadID, contactID, sampleForm(t), agentID, pub, now)
		if err != nil {
			t.Fatal(err)
		}
		if applied, _ := l.FollowDoNotContact(3, true, now); applied || l.ListingState() != platformlead.Listed {
			t.Errorf("an older on (v3) before the lead existed unlisted it or was applied")
		}
		if applied, _ := l.FollowDoNotContact(5, true, now); !applied || l.ListingState() != platformlead.Unlisted {
			t.Errorf("on v5 = applied %v, state %s; want applied and unlisted", applied, l.ListingState())
		}
	})
}

// The browse leaves the purchases out of the exclusive arm because an open exclusive lead (a limit of one, a count below it)
// has no non-failed purchase by anyone. That holds only while the count is exactly the lead's purchases that are not failed,
// after every transition of the purchase saga: a request adds one of each, a confirmation neither, a failure takes both away.
func TestPurchaseCount_IsTheNonFailedPurchasesAfterEveryTransition(t *testing.T) {
	t.Parallel()
	nonFailed := func(l *platformlead.PlatformLead) int {
		n := 0
		for _, p := range l.Purchases() {
			if p.State() != platformlead.PurchaseFailed {
				n++
			}
		}
		return n
	}
	check := func(t *testing.T, l *platformlead.PlatformLead, after string) {
		t.Helper()
		if l.PurchaseCount() != nonFailed(l) {
			t.Errorf("after %s: PurchaseCount %d, non-failed purchases %d", after, l.PurchaseCount(), nonFailed(l))
		}
	}
	l := newLead(t)
	check(t, l, "listing")
	mustDo(t, l.RequestPurchase(purchaseP1, tenantA, memberA, now))
	check(t, l, "a request")
	mustDo(t, l.RequestPurchase(purchaseP2, tenantB, memberB, now))
	check(t, l, "a second request")
	if _, err := l.ConfirmPurchase(purchaseP1, "paid", 100, now); err != nil {
		t.Fatal(err)
	}
	check(t, l, "a confirmation")
	if _, err := l.ConfirmPurchase(purchaseP1, "paid", 100, now); err != nil {
		t.Fatal(err)
	}
	check(t, l, "a repeated confirmation")
	if _, err := l.FailPurchase(purchaseP2, "allowance_exhausted", now); err != nil {
		t.Fatal(err)
	}
	check(t, l, "a failure")
	if _, err := l.FailPurchase(purchaseP2, "allowance_exhausted", now); err != nil {
		t.Fatal(err)
	}
	check(t, l, "a repeated failure")
	mustDo(t, l.RequestPurchase(purchaseP2, tenantB, memberB, now))
	check(t, l, "a request after a failure")
}

const crmLeadX = "01900000-0000-7000-8000-0000000000c1"

func TestLinkCrmLead_RecordsTheLeadOnceAndAReplayIsANoOp(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	mustDo(t, l.RequestPurchase(purchaseP1, tenantA, memberA, now))
	_, err := l.ConfirmPurchase(purchaseP1, "complimentary", 0, now)
	mustDo(t, err)
	l.PullChangedPurchases()

	changed, err := l.LinkCrmLead(purchaseP1, crmLeadX, true)
	if err != nil || !changed {
		t.Fatalf("link: changed=%v err=%v, want the link recorded", changed, err)
	}
	p, _ := l.Purchase(purchaseP1)
	if p.CRMLeadID() != crmLeadX || !p.CRMLinkedExisting() {
		t.Errorf("purchase links %q existing=%v, want %q and true", p.CRMLeadID(), p.CRMLinkedExisting(), crmLeadX)
	}
	if got := l.PullChangedPurchases(); len(got) != 1 {
		t.Errorf("changed purchases = %d, want the linked one", len(got))
	}
	// the same report again, and a different one: the first link stands, nothing is written
	for _, again := range []string{crmLeadX, "01900000-0000-7000-8000-0000000000c2"} {
		if changed, err := l.LinkCrmLead(purchaseP1, again, false); err != nil || changed {
			t.Errorf("link %s again: changed=%v err=%v, want a no-op", again, changed, err)
		}
	}
	if p.CRMLeadID() != crmLeadX || !p.CRMLinkedExisting() {
		t.Errorf("a later report changed the link to %q existing=%v", p.CRMLeadID(), p.CRMLinkedExisting())
	}
	if len(l.PullChangedPurchases()) != 0 {
		t.Error("a no-op link must leave nothing to write")
	}
}

func TestLinkCrmLead_RefusesWhatIsNotLinkable(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	mustDo(t, l.RequestPurchase(purchaseP1, tenantA, memberA, now))
	if _, err := l.LinkCrmLead(purchaseP1, crmLeadX, false); !errors.Is(err, platformlead.ErrPurchaseNotConfirmed) {
		t.Errorf("link a pending purchase: %v, want ErrPurchaseNotConfirmed", err)
	}
	if _, err := l.LinkCrmLead("01900000-0000-7000-8000-0000000009ff", crmLeadX, false); !errors.Is(err, platformlead.ErrPurchaseNotFound) {
		t.Errorf("link an unknown purchase: %v, want ErrPurchaseNotFound", err)
	}
	_, err := l.ConfirmPurchase(purchaseP1, "complimentary", 0, now)
	mustDo(t, err)
	if _, err := l.LinkCrmLead(purchaseP1, "not-a-uuid", false); !errors.Is(err, platformlead.ErrInvalid) {
		t.Errorf("link a malformed CRM lead id: %v, want ErrInvalid", err)
	}
}

// The codes of a refused publish are the plan's, one per field: the web keys its copy on them.
func TestCheckPublishInput_CodesAreThePlans(t *testing.T) {
	t.Parallel()
	zero, tooMany, negative, tooDear := 0, platformlead.MaxSaleLimit+1, int64(-1), int64(platformlead.MaxPricePaisa+1)
	cases := []struct {
		name            string
		tier            platformlead.Tier
		limit           *int
		price           *int64
		field, wantCode string
	}{
		{"unknown tier", platformlead.Tier("platinum"), nil, nil, "tier", "invalid_tier"},
		{"limit below one", platformlead.TierStandard, &zero, nil, "sale_limit", "invalid_sale_limit"},
		{"limit above the cap", platformlead.TierStandard, &tooMany, nil, "sale_limit", "invalid_sale_limit"},
		{"negative price", platformlead.TierStandard, nil, &negative, "price_override_paisa", "invalid_price"},
		{"price above the cap", platformlead.TierStandard, nil, &tooDear, "price_override_paisa", "invalid_price"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			err := platformlead.CheckPublishInput(c.tier, c.limit, c.price)
			require.ErrorIs(t, err, platformlead.ErrInvalid)
			fe, ok := fieldcheck.Of(err)
			require.True(t, ok)
			require.Equal(t, c.field, fe.Field)
			require.Equal(t, c.wantCode, fe.Code)
		})
	}
}
