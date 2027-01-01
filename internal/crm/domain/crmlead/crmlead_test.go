package crmlead_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/stretchr/testify/require"
)

// fixedNow is the deterministic clock used across the table tests so
// the emitted-event timestamps are predictable.
var fixedNow = time.Date(2026, 6, 2, 9, 0, 0, 0, time.UTC)

// Test fixture UUIDs. All aggregate IDs / tenant IDs / membership IDs
// MUST parse as RFC 9562 UUIDs (per reviewer H6 — aggregate
// construction validates UUIDness). The deterministic suffix below
// makes the test events trivially diffable.
const (
	tidLead1         = "01923400-0000-7000-8000-aaaaaaaa0001"
	tidLead2         = "01923400-0000-7000-8000-aaaaaaaa0002"
	tidLeadX         = "01923400-0000-7000-8000-aaaaaaaa0009"
	tidLeadState     = "01923400-0000-7000-8000-aaaaaaaa0010"
	tidTenant1       = "01923400-0000-7000-8000-bbbbbbbb0001"
	tidTenant2       = "01923400-0000-7000-8000-bbbbbbbb0002"
	tidMemCreator    = "01923400-0000-7000-8000-cccccccc0001"
	tidMemActor      = "01923400-0000-7000-8000-cccccccc0002"
	tidMemSales      = "01923400-0000-7000-8000-cccccccc0003"
	tidMemSalesA     = "01923400-0000-7000-8000-cccccccc0004"
	tidMemSalesB     = "01923400-0000-7000-8000-cccccccc0005"
	tidMemManager    = "01923400-0000-7000-8000-cccccccc0006"
	tidMemCloser     = "01923400-0000-7000-8000-cccccccc0007"
	tidMemNew        = "01923400-0000-7000-8000-cccccccc0008"
	tidMemA          = "01923400-0000-7000-8000-cccccccc0009"
	tidMem           = "01923400-0000-7000-8000-cccccccc000a"
	tidActor         = "01923400-0000-7000-8000-cccccccc000b"
	tidPurchase1     = "01923400-0000-7000-8000-dddddddd0001"
	tidPlatformLead1 = "01923400-0000-7000-8000-eeeeeeee0001"
	tidBuyer1        = "01923400-0000-7000-8000-cccccccc000c"
)

// Typed tenant-ID fixtures. The crmlead factories take tenancy.ID
// (typed alias) per TestArch_NoBareTenantIDStrings — tests use the
// typed values directly so the test stays parity with production.
var (
	tenantID1 = tenancy.ID(tidTenant1)
	tenantID2 = tenancy.ID(tidTenant2)
)

func validProfile() crmlead.Profile {
	return crmlead.Profile{
		ContactName:    "Sharma Medical Store",
		PhoneE164:      "+919876543210",
		City:           "Pune",
		District:       "Pune",
		StateCode:      "27",
		Pincode:        "411001",
		BusinessType:   "PCD",
		MedicineSystem: "Allopathic",
		OrderValue:     "Upto25000",
		BuyTimeline:    "WithinWeek",
		HasDrugLicence: true,
		HasGst:         true,
		ProductRanges:  []string{"Antibiotics", "Cardiac"},
		DosageForms:    []string{"Tablet", "Capsule"},
		AddressLine1:   "MG Road 12",
		GSTIN:          "27ABCDE1234F1Z5",
		Extra: crmlead.ExtraProfile{
			HasPan:    true,
			PanNumber: "ABCDE1234F",
			Email:     "owner@sharma.example",
		},
	}
}

func TestNew_HappyPath(t *testing.T) {
	t.Parallel()

	l, err := crmlead.New(crmlead.ID(tidLead1), tenantID1, validProfile(), tidMemCreator, fixedNow)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if l.Stage() != crmlead.StageNew {
		t.Fatalf("Stage: %q", l.Stage())
	}
	if l.Temperature() != crmlead.TemperatureWarm {
		t.Fatalf("Temperature: %q", l.Temperature())
	}

	evs := l.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("events: want 1 got %d", len(evs))
	}
	created, ok := evs[0].(crmlead.Registered)
	if !ok {
		t.Fatalf("event type: %T", evs[0])
	}
	if created.LeadID != crmlead.ID(tidLead1) || created.TenantID != tenantID1 || created.Source != crmlead.RegisteredManual {
		t.Fatalf("event fields: %+v", created)
	}
	// PullEvents drains.
	if got := l.PullEvents(); len(got) != 0 {
		t.Fatalf("second PullEvents should be empty, got %d", len(got))
	}
}

func TestNew_InvariantViolations(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		mut  func(*crmlead.Profile)
		id   crmlead.ID
		tid  tenancy.ID
	}{
		{name: "missing id", mut: func(*crmlead.Profile) {}, id: "", tid: tenantID1},
		{name: "non-uuid id", mut: func(*crmlead.Profile) {}, id: crmlead.ID("not-a-uuid"), tid: tenantID1},
		{name: "missing tenant", mut: func(*crmlead.Profile) {}, id: crmlead.ID(tidLead1), tid: ""},
		{name: "non-uuid tenant", mut: func(*crmlead.Profile) {}, id: crmlead.ID(tidLead1), tid: tenancy.ID("not-a-uuid")},
		{name: "missing contact_name", mut: func(p *crmlead.Profile) { p.ContactName = "" }, id: crmlead.ID(tidLead1), tid: tenantID1},
		{name: "bad phone format", mut: func(p *crmlead.Profile) { p.PhoneE164 = "9876543210" }, id: crmlead.ID(tidLead1), tid: tenantID1},
		{name: "bad phone length", mut: func(p *crmlead.Profile) { p.PhoneE164 = "+91987" }, id: crmlead.ID(tidLead1), tid: tenantID1},
		{name: "bad pincode too short", mut: func(p *crmlead.Profile) { p.Pincode = "12345" }, id: crmlead.ID(tidLead1), tid: tenantID1},
		{name: "bad pincode too long", mut: func(p *crmlead.Profile) { p.Pincode = "1234567" }, id: crmlead.ID(tidLead1), tid: tenantID1},
		{name: "bad pincode leading zero", mut: func(p *crmlead.Profile) { p.Pincode = "000000" }, id: crmlead.ID(tidLead1), tid: tenantID1},
		{name: "bad business_type", mut: func(p *crmlead.Profile) { p.BusinessType = "Wholesale" }, id: crmlead.ID(tidLead1), tid: tenantID1},
		{name: "bad medicine_system", mut: func(p *crmlead.Profile) { p.MedicineSystem = "Homeopathic" }, id: crmlead.ID(tidLead1), tid: tenantID1},
		{name: "bad order_value", mut: func(p *crmlead.Profile) { p.OrderValue = "Below100" }, id: crmlead.ID(tidLead1), tid: tenantID1},
		{name: "bad buy_timeline", mut: func(p *crmlead.Profile) { p.BuyTimeline = "Tomorrow" }, id: crmlead.ID(tidLead1), tid: tenantID1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := validProfile()
			tc.mut(&p)
			_, err := crmlead.New(tc.id, tc.tid, p, tidActor, fixedNow)
			if err == nil {
				t.Fatalf("want error")
			}
			if !errors.Is(err, crmlead.ErrInvalid) {
				t.Fatalf("want ErrInvalid, got %v", err)
			}
		})
	}
}

func TestNewFromPurchaseSnapshot_HappyPath(t *testing.T) {
	t.Parallel()
	snap := crmlead.PurchaseSnapshot{
		PurchaseID:              tidPurchase1,
		PlatformLeadID:          tidPlatformLead1,
		PurchasedByMembershipID: tidBuyer1,
		ContactName:             "Naresh Pharma",
		MobileE164:              "+919812345678",
		Email:                   "naresh@example.com",
		PinCode:                 "560001",
		City:                    "Bengaluru",
		District:                "Bengaluru Urban",
		State:                   "Karnataka",
		Street:                  "MG Road 1",
		HasDrugLicence:          true,
		HasGst:                  true,
		GstNumber:               "29ABCDE1234F1Z5",
		HasPan:                  true,
		PanNumber:               "ABCDE1234F",
		BusinessType:            "PCD",
		MedicineSystem:          "Ayurvedic",
		ProductRanges:           []string{"Wellness"},
		DosageForms:             []string{"Syrup"},
		OrderValue:              "Above50000",
		BuyTimeline:             "Within15Days",
	}
	l, err := crmlead.NewFromPurchaseSnapshot(crmlead.ID(tidLead2), tenantID2, snap, fixedNow)
	if err != nil {
		t.Fatalf("NewFromPurchaseSnapshot: %v", err)
	}
	if l.SourcePurchaseID() != tidPurchase1 {
		t.Fatalf("SourcePurchaseID: %q", l.SourcePurchaseID())
	}
	if l.SourcePlatformLeadID() != tidPlatformLead1 {
		t.Fatalf("SourcePlatformLeadID: %q", l.SourcePlatformLeadID())
	}
	if l.Profile().Extra.Email != "naresh@example.com" {
		t.Fatalf("Extra.Email: %q", l.Profile().Extra.Email)
	}
	if l.Profile().StateCode != "29" {
		t.Fatalf("StateCode: %q, want Karnataka's 29 read from the form's state name", l.Profile().StateCode)
	}
	evs := l.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("events: %d", len(evs))
	}
	if got := evs[0].(crmlead.Registered).Source; got != crmlead.RegisteredPurchased {
		t.Fatalf("Registered.Source: %q", got)
	}
}

// A purchased lead's state text is read leniently (gststate.Resolve: spacing, case, '&', punctuation,
// former names); text that names no state is left unset, never guessed, and the lead is still made.
func TestNewFromPurchaseSnapshot_ReadsTheFormsStateLeniently(t *testing.T) {
	t.Parallel()
	for typed, want := range map[string]string{
		"Orissa": "21", " NEW  Delhi ": "07", "Jammu & Kashmir": "01", "Pondicherry": "34", "Uttaranchal": "05",
		"Daman and Diu": "26", "Maharastra": "", "Bombay": "", "": "",
	} {
		snap := crmlead.PurchaseSnapshot{
			PurchaseID: tidPurchase1, ContactName: "Naresh Pharma", MobileE164: "+919812345678", State: typed,
		}
		l, err := crmlead.NewFromPurchaseSnapshot(crmlead.ID(tidLeadX), tenantID1, snap, fixedNow)
		if err != nil {
			t.Fatalf("state %q: %v", typed, err)
		}
		if got := l.Profile().StateCode; got != want {
			t.Errorf("state %q: StateCode %q, want %q", typed, got, want)
		}
	}
}

func TestNewFromPurchaseSnapshot_RejectsMissingPurchaseID(t *testing.T) {
	t.Parallel()
	snap := crmlead.PurchaseSnapshot{
		ContactName: "X", MobileE164: "+919812345678",
	}
	_, err := crmlead.NewFromPurchaseSnapshot(crmlead.ID(tidLeadX), tenantID1, snap, fixedNow)
	if !errors.Is(err, crmlead.ErrInvalid) {
		t.Fatalf("want ErrInvalid, got %v", err)
	}
}

// The registration names the receiver, then the assignment follows: a consumer of crm.leads_registered.v1 sees the owner
// without waiting for crm.lead_assigned.v1.
func TestNewFromPurchaseSnapshot_AssignedRegistrationCarriesAssignee(t *testing.T) {
	t.Parallel()
	snap := crmlead.PurchaseSnapshot{
		PurchaseID: "01923400-0000-7000-8000-dddddddd0a02", ContactName: "X", MobileE164: "+919812345678",
		PurchasedByMembershipID: tidMemManager, AssignTo: tidMemSales,
	}
	l, err := crmlead.NewFromPurchaseSnapshot(crmlead.ID(tidLeadX), tenantID1, snap, fixedNow)
	if err != nil {
		t.Fatalf("NewFromPurchaseSnapshot: %v", err)
	}
	evs := l.PullEvents()
	if len(evs) != 2 {
		t.Fatalf("events: %d", len(evs))
	}
	if reg, ok := evs[0].(crmlead.Registered); !ok || reg.Assignee != tidMemSales {
		t.Fatalf("registration: %#v", evs[0])
	}
	asg, ok := evs[1].(crmlead.AssignedEvent)
	if !ok || asg.AssigneeMembershipID != tidMemSales || asg.AssignedByMembershipID != tidMemManager {
		t.Fatalf("assignment: %#v", evs[1])
	}
}

// ----- Stage state-machine tests --------------------------------------------

func newLead(t *testing.T) *crmlead.CrmLead {
	t.Helper()
	l, err := crmlead.New(crmlead.ID(tidLeadState), tenantID1, validProfile(), tidMemActor, fixedNow)
	if err != nil {
		t.Fatalf("seed New: %v", err)
	}
	_ = l.PullEvents() // discard Registered so test asserts only the transition emit
	return l
}

func TestChangeStage_HappyForwardChain(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	for _, target := range []crmlead.Stage{crmlead.StageContacted, crmlead.StageInterested, crmlead.StageNegotiation} {
		if err := l.ChangeStage(target, tidMemSales, "advancing", fixedNow); err != nil {
			t.Fatalf("ChangeStage %s: %v", target, err)
		}
		if l.Stage() != target {
			t.Fatalf("stage = %q, want %q", l.Stage(), target)
		}
		evs := l.PullEvents()
		if len(evs) != 1 {
			t.Fatalf("events on %s: %d", target, len(evs))
		}
		got, ok := evs[0].(crmlead.StageChangedEvent)
		if !ok || got.NewStage != target {
			t.Fatalf("event: %+v", evs[0])
		}
	}
}

func TestChangeStage_IdempotentSelfTransition(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	if err := l.ChangeStage(crmlead.StageNew, tidMemSales, "", fixedNow); err != nil {
		t.Fatalf("self ChangeStage: %v", err)
	}
	if evs := l.PullEvents(); len(evs) != 0 {
		t.Fatalf("self transition should emit no event, got %d", len(evs))
	}
}

func TestChangeStage_RejectsSkip(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	err := l.ChangeStage(crmlead.StageNegotiation, tidMemSales, "", fixedNow)
	if !errors.Is(err, crmlead.ErrInvalid) {
		t.Fatalf("want ErrInvalid, got %v", err)
	}
}

func TestChangeStage_RejectsBacktrack(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	if err := l.ChangeStage(crmlead.StageContacted, tidMemSales, "", fixedNow); err != nil {
		t.Fatalf("setup: %v", err)
	}
	_ = l.PullEvents()
	err := l.ChangeStage(crmlead.StageNew, tidMemSales, "", fixedNow)
	if !errors.Is(err, crmlead.ErrInvalid) {
		t.Fatalf("want ErrInvalid, got %v", err)
	}
}

func TestChangeStage_RejectsDirectConvertOrLose(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	for _, target := range []crmlead.Stage{crmlead.StageConverted, crmlead.StageLost} {
		if err := l.ChangeStage(target, tidMem, "", fixedNow); !errors.Is(err, crmlead.ErrInvalid) {
			t.Fatalf("target %s: want ErrInvalid, got %v", target, err)
		}
	}
}

func TestChangeStage_TerminalRefused(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	if err := l.Convert(tidMemCloser, fixedNow); err != nil {
		t.Fatalf("Convert: %v", err)
	}
	_ = l.PullEvents()
	err := l.ChangeStage(crmlead.StageContacted, tidMem, "", fixedNow)
	if !errors.Is(err, crmlead.ErrTerminal) {
		t.Fatalf("want ErrTerminal, got %v", err)
	}
}

// ----- Temperature tests ----------------------------------------------------

func TestChangeTemperature_FreeTransition(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	for _, target := range []crmlead.Temperature{crmlead.TemperatureHot, crmlead.TemperatureCold, crmlead.TemperatureDead, crmlead.TemperatureWarm} {
		if err := l.ChangeTemperature(target, tidMem, fixedNow); err != nil {
			t.Fatalf("ChangeTemperature %s: %v", target, err)
		}
		if l.Temperature() != target {
			t.Fatalf("temperature: %q want %q", l.Temperature(), target)
		}
	}
}

func TestChangeTemperature_IdempotentSelf(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	if err := l.ChangeTemperature(crmlead.TemperatureWarm, tidMem, fixedNow); err != nil {
		t.Fatalf("err: %v", err)
	}
	if evs := l.PullEvents(); len(evs) != 0 {
		t.Fatalf("self change should emit no event, got %d", len(evs))
	}
}

func TestChangeTemperature_RejectsTerminal(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	if err := l.Lose(tidMem, crmlead.LostOther, "no budget", fixedNow); err != nil {
		t.Fatalf("Lose: %v", err)
	}
	_ = l.PullEvents()
	err := l.ChangeTemperature(crmlead.TemperatureHot, tidMem, fixedNow)
	if !errors.Is(err, crmlead.ErrTerminal) {
		t.Fatalf("want ErrTerminal, got %v", err)
	}
}

// ----- Convert / Lose -------------------------------------------------------

func TestConvert_Terminal(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	if err := l.Convert(tidMemCloser, fixedNow); err != nil {
		t.Fatalf("Convert: %v", err)
	}
	if l.Stage() != crmlead.StageConverted {
		t.Fatalf("stage: %q", l.Stage())
	}
	if !l.ConvertedAt().Equal(fixedNow) {
		t.Fatalf("ConvertedAt: %v", l.ConvertedAt())
	}
	if l.ConvertedByMembershipID() != tidMemCloser {
		t.Fatalf("ConvertedByMembershipID: %q", l.ConvertedByMembershipID())
	}
	evs := l.PullEvents()
	if len(evs) != 2 {
		t.Fatalf("events: %d", len(evs))
	}
	if ph, ok := evs[1].(crmlead.CustomerPhoneSetEvent); !ok || ph.PhoneE164 != l.Profile().PhoneE164 || ph.PhoneE164 == "" {
		t.Fatalf("customer phone event: %+v", evs[1])
	}
	// A customer whose number is corrected reports the new one.
	next := "+919812300000"
	if _, err := l.UpdateProfile(crmlead.ProfilePatch{PhoneE164: &next}, tidMemCloser, fixedNow); err != nil {
		t.Fatalf("UpdateProfile: %v", err)
	}
	if edited := l.PullEvents(); len(edited) != 1 || edited[0].(crmlead.CustomerPhoneSetEvent).PhoneE164 != next {
		t.Fatalf("events after the phone edit: %+v", edited)
	}
	got, ok := evs[0].(crmlead.ConvertedEvent)
	if !ok || got.ConvertedByMembershipID != tidMemCloser {
		t.Fatalf("event: %+v", evs[0])
	}
	// Second Convert is refused.
	if err := l.Convert(tidMemCloser, fixedNow); !errors.Is(err, crmlead.ErrTerminal) {
		t.Fatalf("second Convert: want ErrTerminal, got %v", err)
	}
}

func TestLose_TerminalWithReason(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	if err := l.Lose(tidMemCloser, crmlead.LostOther, "competitor won pricing", fixedNow); err != nil {
		t.Fatalf("Lose: %v", err)
	}
	if l.Stage() != crmlead.StageLost {
		t.Fatalf("stage: %q", l.Stage())
	}
	if l.LostReason() != "competitor won pricing" {
		t.Fatalf("LostReason: %q", l.LostReason())
	}
	if got := l.PullEvents(); len(got) != 1 {
		t.Fatalf("events: %d", len(got))
	}
}

func TestLose_RequiresReason(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	if err := l.Lose(tidMem, crmlead.LostOther, "", fixedNow); !errors.Is(err, crmlead.ErrInvalid) {
		t.Fatalf("want ErrInvalid, got %v", err)
	}
}

func TestLose_RejectsAfterConvert(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	if err := l.Convert(tidMem, fixedNow); err != nil {
		t.Fatalf("Convert: %v", err)
	}
	_ = l.PullEvents()
	err := l.Lose(tidMem, crmlead.LostOther, "too late", fixedNow)
	if !errors.Is(err, crmlead.ErrTerminal) {
		t.Fatalf("want ErrTerminal, got %v", err)
	}
}

// ----- Assign tests ---------------------------------------------------------

func TestAssign_FirstAssignment(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	if err := l.Assign(tidMemSalesA, tidMemManager, "initial routing", fixedNow); err != nil {
		t.Fatalf("Assign: %v", err)
	}
	if l.AssigneeMembershipID() != tidMemSalesA {
		t.Fatalf("AssigneeMembershipID: %q", l.AssigneeMembershipID())
	}
	evs := l.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("events: %d", len(evs))
	}
	got, ok := evs[0].(crmlead.AssignedEvent)
	if !ok || got.PreviousAssignee != "" || got.AssigneeMembershipID != tidMemSalesA {
		t.Fatalf("event: %+v", evs[0])
	}
}

func TestAssign_Reassignment(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	if err := l.Assign(tidMemSalesA, tidMemManager, "initial", fixedNow); err != nil {
		t.Fatalf("Assign 1: %v", err)
	}
	_ = l.PullEvents()
	if err := l.Assign(tidMemSalesB, tidMemManager, "rebalance", fixedNow); err != nil {
		t.Fatalf("Assign 2: %v", err)
	}
	evs := l.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("events: %d", len(evs))
	}
	got := evs[0].(crmlead.AssignedEvent)
	if got.PreviousAssignee != tidMemSalesA || got.AssigneeMembershipID != tidMemSalesB {
		t.Fatalf("event: %+v", got)
	}
}

// Review G4 final M-6: each real assignment advances a per-lead fencing token under the lead's row
// lock, and the event carries it, so consumers order assignments by it, not by any server's clock. An
// idempotent re-assignment does not advance it.
func TestAssign_CarriesAMonotonicFencingToken(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	var seen []int64
	for _, who := range []string{tidMemSalesA, tidMemSalesB, tidMemSalesB, tidMemSalesA} {
		if err := l.Assign(who, tidMemManager, "r", fixedNow); err != nil { // the same instant: only the token orders them
			t.Fatalf("Assign: %v", err)
		}
		for _, ev := range l.PullEvents() {
			seen = append(seen, ev.(crmlead.AssignedEvent).Version)
		}
	}
	if want := []int64{1, 2, 3}; !slices.Equal(seen, want) {
		t.Fatalf("event versions = %v, want %v (the repeat of the same assignee emits nothing)", seen, want)
	}
	if l.AssignmentVersion() != 3 {
		t.Fatalf("AssignmentVersion = %d, want 3", l.AssignmentVersion())
	}
}

func TestAssign_IdempotentSame(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	if err := l.Assign(tidMemA, tidMemManager, "", fixedNow); err != nil {
		t.Fatalf("Assign: %v", err)
	}
	_ = l.PullEvents()
	if err := l.Assign(tidMemA, tidMemManager, "ignored", fixedNow); err != nil {
		t.Fatalf("Assign idempotent: %v", err)
	}
	if evs := l.PullEvents(); len(evs) != 0 {
		t.Fatalf("idempotent should emit no event, got %d", len(evs))
	}
}

// ADR 0076 W6: a converted lead is a customer and a lost lead is still someone's record; both can
// change hands (a leaver's customers must get a new owner). The stage does not move.
func TestAssign_TerminalLeadsMayChangeHands(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(*crmlead.CrmLead) error{
		"converted": func(l *crmlead.CrmLead) error { return l.Convert(tidMem, fixedNow) },
		"lost":      func(l *crmlead.CrmLead) error { return l.Lose(tidMem, crmlead.LostOther, "no budget", fixedNow) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLead(t)
			if err := end(l); err != nil {
				t.Fatalf("end: %v", err)
			}
			stage := l.Stage()
			_ = l.PullEvents()
			if err := l.Assign(tidMemNew, tidMemManager, "handover", fixedNow); err != nil {
				t.Fatalf("Assign on a %s lead: %v", name, err)
			}
			if l.AssigneeMembershipID() != tidMemNew || l.Stage() != stage {
				t.Fatalf("assignee %q stage %s, want %q and %s", l.AssigneeMembershipID(), l.Stage(), tidMemNew, stage)
			}
		})
	}
}

// ----- Stage helpers --------------------------------------------------------

func TestStage_Catalog(t *testing.T) {
	t.Parallel()
	for _, s := range []crmlead.Stage{crmlead.StageNew, crmlead.StageContacted, crmlead.StageInterested, crmlead.StageNegotiation, crmlead.StageConverted, crmlead.StageLost} {
		if !s.IsValid() {
			t.Fatalf("Stage %q should be valid", s)
		}
	}
	if crmlead.Stage("nope").IsValid() {
		t.Fatal("unknown Stage should be invalid")
	}
	if !crmlead.StageConverted.IsTerminal() || !crmlead.StageLost.IsTerminal() {
		t.Fatal("converted/lost must be terminal")
	}
	if crmlead.StageNew.IsTerminal() {
		t.Fatal("new must NOT be terminal")
	}
}

func TestParseStageAndTemperature(t *testing.T) {
	t.Parallel()
	stage := func(in string) (string, error) { v, err := crmlead.ParseStage(in); return string(v), err }
	temp := func(in string) (string, error) { v, err := crmlead.ParseTemperature(in); return string(v), err }
	for _, tc := range []struct {
		name    string
		parse   func(string) (string, error)
		in      string
		want    string
		wantErr bool
	}{
		{"stage ok", stage, "contacted", string(crmlead.StageContacted), false},
		{"stage unknown", stage, "Maybe", "", true},
		{"temperature ok", temp, "cold", string(crmlead.TemperatureCold), false},
		{"temperature unknown", temp, "lukewarm", "", true},
	} {
		got, err := tc.parse(tc.in)
		if tc.wantErr {
			if !errors.Is(err, crmlead.ErrInvalid) {
				t.Errorf("%s: want ErrInvalid, got %v", tc.name, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%s: got %q, %v want %q", tc.name, got, err, tc.want)
		}
	}
}

// ----- UnmarshalFromDB ------------------------------------------------------

func TestUnmarshalFromDB_RoundTrip(t *testing.T) {
	t.Parallel()
	snap := crmlead.Snapshot{
		ID:                    "lead-r",
		TenantID:              "tenant-r",
		Profile:               validProfile(),
		Stage:                 crmlead.StageNegotiation,
		Temperature:           crmlead.TemperatureHot,
		SourcePurchaseID:      "p-1",
		SourcePlatformLeadID:  tidPlatformLead1,
		AssigneeMembershipID:  tidMemA,
		AssignedAt:            fixedNow,
		CreatedAt:             fixedNow,
		CreatedByMembershipID: "mem-buyer",
	}
	l := crmlead.UnmarshalFromDB(snap)
	if l.Stage() != crmlead.StageNegotiation || l.Temperature() != crmlead.TemperatureHot {
		t.Fatalf("stage/temp: %s %s", l.Stage(), l.Temperature())
	}
	if l.SourcePurchaseID() != "p-1" || l.SourcePlatformLeadID() != tidPlatformLead1 {
		t.Fatalf("source: %q %q", l.SourcePurchaseID(), l.SourcePlatformLeadID())
	}
	if l.AssigneeMembershipID() != tidMemA {
		t.Fatalf("assignee: %q", l.AssigneeMembershipID())
	}
	if l.PullEvents() != nil {
		t.Fatal("UnmarshalFromDB should emit no events")
	}
}

// I6: a lose reason over its limit is a field-named, stable refusal (it used to
// travel to the wire as invalid_stage).
func TestLose_ReasonTooLong_IsTextLimit(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	err := l.Lose(tidMemCloser, crmlead.LostOther, strings.Repeat("x", 1001), fixedNow)
	te, ok := textlimit.Of(err)
	if !errors.Is(err, crmlead.ErrInvalid) || !ok || te.Code() != "reason_too_long" {
		t.Fatalf("want ErrInvalid + reason_too_long, got %v", err)
	}
	if l.Stage() == crmlead.StageLost {
		t.Fatal("a refused lose must not change the stage")
	}
}

// M1: a stage-change reason holding U+0000 is refused (it travels in the event
// to consumers that store it), and the stage does not move.
func TestChangeStage_ReasonWithNUL_IsRefused(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	before := l.Stage()
	err := l.ChangeStage(crmlead.StageContacted, tidMemCloser, "called\x00back", fixedNow)
	te, ok := textlimit.Of(err)
	if !errors.Is(err, crmlead.ErrInvalid) || !ok || te.Code() != "reason_invalid_characters" {
		t.Fatalf("want ErrInvalid + reason_invalid_characters, got %v", err)
	}
	if l.Stage() != before {
		t.Fatal("a refused stage change must not move the lead")
	}
}

const testBatch = "01923400-0000-7000-8000-bbbbbbbb0001"

func TestChangeStageInBatch_TheEventNamesTheBatch(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	if err := l.ChangeStageInBatch(crmlead.StageContacted, tidMemSales, "", testBatch, fixedNow); err != nil {
		t.Fatalf("ChangeStageInBatch: %v", err)
	}
	evs := l.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("events = %d, want 1", len(evs))
	}
	if e, ok := evs[0].(crmlead.StageChangedEvent); !ok || e.BatchID != testBatch {
		t.Fatalf("event = %#v, want a StageChangedEvent with BatchID %q", evs[0], testBatch)
	}
}

func TestChangeTemperatureInBatch_TheEventNamesTheBatch(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	if err := l.ChangeTemperatureInBatch(crmlead.TemperatureHot, tidMemSales, testBatch, fixedNow); err != nil {
		t.Fatalf("ChangeTemperatureInBatch: %v", err)
	}
	evs := l.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("events = %d, want 1", len(evs))
	}
	if e, ok := evs[0].(crmlead.TemperatureChangedEvent); !ok || e.BatchID != testBatch {
		t.Fatalf("event = %#v, want a TemperatureChangedEvent with BatchID %q", evs[0], testBatch)
	}
}

func TestConvertAndLoseInBatch_TheEventsNameTheBatch(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	if err := l.ConvertInBatch(tidMemSales, testBatch, fixedNow); err != nil {
		t.Fatalf("ConvertInBatch: %v", err)
	}
	if e, ok := l.PullEvents()[0].(crmlead.ConvertedEvent); !ok || e.BatchID != testBatch {
		t.Fatalf("converted event batch = %q, want %q", e.BatchID, testBatch)
	}
	m := newLead(t)
	if err := m.LoseInBatch(tidMemSales, crmlead.LostOther, "bought elsewhere", testBatch, fixedNow); err != nil {
		t.Fatalf("LoseInBatch: %v", err)
	}
	if e, ok := m.PullEvents()[0].(crmlead.LostEvent); !ok || e.BatchID != testBatch {
		t.Fatalf("lost event batch = %q, want %q", e.BatchID, testBatch)
	}
}

// M2: contact_name is limited to 200 CHARACTERS (CHECK on length()); the domain
// used to count bytes and refuse a Hindi name of 67 letters.
func TestNew_ContactNameLimitCountsCharactersNotBytes(t *testing.T) {
	t.Parallel()
	p := validProfile()
	p.ContactName = strings.Repeat("क", 200) // 600 bytes
	if _, err := crmlead.New(crmlead.ID(tidLeadState), tenantID1, p, tidMemActor, fixedNow); err != nil {
		t.Fatalf("200 Devanagari characters must be accepted: %v", err)
	}
	p.ContactName = strings.Repeat("क", 201)
	_, err := crmlead.New(crmlead.ID(tidLeadState), tenantID1, p, tidMemActor, fixedNow)
	if te, ok := textlimit.Of(err); !errors.Is(err, crmlead.ErrInvalid) || !ok || te.Code() != "contact_name_too_long" || te.Unit != textlimit.UnitChars {
		t.Fatalf("201 characters must be refused as contact_name_too_long (characters), got %v", err)
	}
	p.ContactName = "   "
	if _, err := crmlead.New(crmlead.ID(tidLeadState), tenantID1, p, tidMemActor, fixedNow); !errors.Is(err, crmlead.ErrInvalid) {
		t.Fatalf("a blank contact name must stay refused, got %v", err)
	}
}

// Every way a lead comes to be records Registered, once, with how it came to be: the manual factories as
// manual, a purchase as purchased, an import as import under its origin.
func TestCrmLead_EveryFactoryRecordsRegistered(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(ids.NewV7().String())
	origin := anOrigin()
	p := validProfile()
	p.Pincode = "560001"
	snap := crmlead.PurchaseSnapshot{PurchaseID: ids.NewV7().String(), PlatformLeadID: ids.NewV7().String(),
		ContactName: "Naresh Pharma", MobileE164: "+919812345678", PinCode: "560001", State: "Karnataka"}
	for _, tc := range []struct {
		name              string
		make              func(id crmlead.ID) (*crmlead.CrmLead, error)
		source            crmlead.RegisteredSource
		origin            *bulkimport.Origin
		stage             crmlead.Stage
		phone, purchaseID string
	}{
		{"New", func(id crmlead.ID) (*crmlead.CrmLead, error) { return crmlead.New(id, tid, p, "", fixedNow) }, crmlead.RegisteredManual, nil, crmlead.StageNew, p.PhoneE164, ""},
		{"NewManual", func(id crmlead.ID) (*crmlead.CrmLead, error) { return crmlead.NewManual(id, tid, p, "", fixedNow) }, crmlead.RegisteredManual, nil, crmlead.StageNew, p.PhoneE164, ""},
		{"NewFromPurchaseSnapshot", func(id crmlead.ID) (*crmlead.CrmLead, error) {
			return crmlead.NewFromPurchaseSnapshot(id, tid, snap, fixedNow)
		}, crmlead.RegisteredPurchased, nil, crmlead.StageNew, "+919812345678", snap.PurchaseID},
		{"NewImported", func(id crmlead.ID) (*crmlead.CrmLead, error) {
			return crmlead.NewImported(id, tid, crmlead.Profile{ContactName: "Sharma Medicals"}, origin, ids.NewV7().String(), uuid.Nil, fixedNow)
		}, crmlead.RegisteredImport, &origin, crmlead.StageConverted, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			id := crmlead.ID(ids.NewV7().String())
			l, err := tc.make(id)
			require.NoError(t, err)
			require.Equal(t, []crmlead.Event{crmlead.Registered{LeadID: id, TenantID: tid, Source: tc.source, Origin: tc.origin, Stage: tc.stage, PurchaseID: tc.purchaseID, At: fixedNow}}, l.PullEvents())
		})
	}
}

// LVR-M7: the one exactly-one-actor check of the CRM's moves trims both ids and refuses nobody, both,
// and a non-UUID, for the lead, the reminder and the assignment-history row alike.
func TestNewMovedBy_ExactlyOneTrimmedActor(t *testing.T) {
	t.Parallel()
	got, err := crmlead.NewMovedBy("  "+tidMemManager+" ", "  ")
	if err != nil || got != (crmlead.MovedBy{Member: tidMemManager}) {
		t.Fatalf("a padded member: %+v %v", got, err)
	}
	if got, err := crmlead.NewMovedBy("", tidMemManager); err != nil || got.Operator != tidMemManager || got.Member != "" {
		t.Fatalf("an operator: %+v %v", got, err)
	}
	for name, by := range map[string][2]string{"nobody": {" ", ""}, "both": {tidMemManager, tidMemManager}, "not a uuid": {"ravi", ""}} {
		if _, err := crmlead.NewMovedBy(by[0], by[1]); !errors.Is(err, crmlead.ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
}

// ADR 0077: a move made by platform staff names the operator and no member, so a handover the platform
// started is never stamped with the leaver; nobody, or both, is refused.
func TestAssignInBatchAs_StaffNamesTheOperatorAndNoMember(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	if err := l.AssignInBatchAs(tidMemSalesA, "", tidMemManager, "Left the company", "", fixedNow); err != nil {
		t.Fatalf("AssignInBatchAs: %v", err)
	}
	ev, ok := l.PullEvents()[0].(crmlead.AssignedEvent)
	if !ok || ev.AssignedByMembershipID != "" || ev.ActOperatorID != tidMemManager {
		t.Fatalf("event: %+v, want no member and the operator", ev)
	}
	for name, by := range map[string][2]string{
		"nobody": {"", ""},
		"both":   {tidMemManager, tidMemManager},
	} {
		if err := newLead(t).AssignInBatchAs(tidMemSalesA, by[0], by[1], "", "", fixedNow); !errors.Is(err, crmlead.ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
}

func TestLead_LoseNeedsACode(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	by := "0190a000-0000-7000-8000-000000000001"
	for name, tc := range map[string]struct {
		code   crmlead.LostReasonCode
		reason string
		ok     bool
	}{
		"no code":             {"", "bought elsewhere", false},
		"unknown code":        {"whim", "x", false},
		"other without words": {crmlead.LostOther, " ", false},
		"code alone":          {crmlead.LostPrice, "", true},
		"other with words":    {crmlead.LostOther, "moved abroad", true},
	} {
		l := newLead(t)
		err := l.Lose(by, tc.code, tc.reason, now)
		if (err == nil) != tc.ok || (!tc.ok && !errors.Is(err, crmlead.ErrInvalid)) {
			t.Errorf("%s: err = %v", name, err)
		}
		if tc.ok && (l.LostReasonCode() != tc.code || l.Stage() != crmlead.StageLost) {
			t.Errorf("%s: stage %s code %q", name, l.Stage(), l.LostReasonCode())
		}
	}
}

func TestLead_ReopenOnlyFromLost(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	by := "0190a000-0000-7000-8000-000000000001"
	l := newLead(t)
	if err := l.Reopen(by, now); !errors.Is(err, crmlead.ErrNotLost) {
		t.Fatalf("reopen a new lead: err = %v", err)
	}
	if err := l.Lose(by, crmlead.LostPrice, "too dear", now); err != nil {
		t.Fatal(err)
	}
	l.PullEvents()
	if err := l.Reopen(by, now); err != nil {
		t.Fatal(err)
	}
	if l.Stage() != crmlead.StageContacted || !l.LostAt().IsZero() || l.LostByMembershipID() != "" || l.LostReason() != "" || l.LostReasonCode() != "" {
		t.Fatalf("after reopen: %s %v %q %q", l.Stage(), l.LostAt(), l.LostReason(), l.LostReasonCode())
	}
	events := l.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events = %v", events)
	}
	if e, ok := events[0].(crmlead.ReopenedEvent); !ok || e.ReopenedByMembershipID != by {
		t.Fatalf("event = %#v", events[0])
	}
}

// The lead form bounds the street, so the ingest takes it whole or not at all: it is never cut.
func TestNewFromPurchaseSnapshot_ALongStreetIsRefusedNotCut(t *testing.T) {
	t.Parallel()
	snap := crmlead.PurchaseSnapshot{PurchaseID: ids.NewV7().String(), PlatformLeadID: ids.NewV7().String(),
		ContactName: "Naresh Pharma", MobileE164: "+919812345678", Street: strings.Repeat("a", 201)}
	_, err := crmlead.NewFromPurchaseSnapshot(crmlead.ID(tidLeadX), tenantID1, snap, fixedNow)
	require.ErrorIs(t, err, crmlead.ErrInvalid)
}
