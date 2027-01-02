package commercesettings_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/drugschedule"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/commercesettings"
)

var (
	t0       = time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	tenantID = tenancy.ID(uuid.NewString())
	actor    = commercesettings.Actor{MembershipID: memberid.ID(uuid.NewString())}
)

func fresh(t *testing.T) *commercesettings.Settings {
	t.Helper()
	s, err := commercesettings.New(tenantID)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return s
}

func patch(t *testing.T, kv map[string]any) commercepolicy.Changes {
	t.Helper()
	out := commercepolicy.Changes{}
	for k, v := range kv {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		out[k] = b
	}
	return out
}

func TestNew_ReadsTheDefaultsAtVersionZeroThroughInitial(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	if s.Version() != 0 {
		t.Fatalf("version = %d, want 0 (nothing stored yet)", s.Version())
	}
	if diff := cmp.Diff(commercepolicy.Initial().Policy, s.Policy()); diff != "" {
		t.Fatalf("a tenant with no row must read commercepolicy.Initial():\n%s", diff)
	}
	if len(s.PullEvents()) != 0 {
		t.Fatal("reading defaults is not a change")
	}
}

func TestSeed_FirstVersionOnce(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	if err := s.Seed(t0, slabIDs()); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	if s.Version() != 1 {
		t.Fatalf("version = %d, want 1", s.Version())
	}
	evs := s.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("events = %d, want 1", len(evs))
	}
	pc, ok := evs[0].(commercesettings.PolicyChangedEvent)
	if !ok || pc.Version != 1 || pc.Reason != commercesettings.ReasonInitial {
		t.Fatalf("seed event = %+v", evs[0])
	}
	if err := s.Seed(t0, slabIDs()); !errors.Is(err, commercesettings.ErrAlreadySeeded) {
		t.Fatalf("second Seed = %v, want ErrAlreadySeeded (replay is harmless)", err)
	}
}

func TestChange_BumpsVersionRecordsKeysAndEmitsOneEvent(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	res, err := s.Change(commercesettings.ChangeInput{
		ExpectedVersion: 0, Changes: patch(t, map[string]any{"expiry.stop_months_before": 2}),
		Actor: actor, MayManage: true, Now: t0,
	})
	if err != nil {
		t.Fatalf("Change: %v", err)
	}
	if !res.Changed || s.Version() != 1 || s.Policy().Expiry.StopMonthsBefore != 2 {
		t.Fatalf("result %+v version %d policy %+v", res, s.Version(), s.Policy().Expiry)
	}
	evs := s.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("events = %d", len(evs))
	}
	ev := evs[0].(commercesettings.PolicyChangedEvent)
	if diff := cmp.Diff([]string{"expiry.stop_months_before"}, ev.ChangedKeys); diff != "" {
		t.Fatal(diff)
	}
	if ev.Actor != actor || ev.Version != 1 || ev.TenantID != tenantID {
		t.Fatalf("event = %+v", ev)
	}
}

func TestChange_StaleExpectedVersionIsAConflictAndChangesNothing(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	if _, err := s.Change(commercesettings.ChangeInput{ExpectedVersion: 0, Changes: patch(t, map[string]any{"credit.enabled": false}), Actor: actor, MayManage: true, Now: t0}); err != nil {
		t.Fatal(err)
	}
	s.PullEvents()
	_, err := s.Change(commercesettings.ChangeInput{ExpectedVersion: 0, Changes: patch(t, map[string]any{"credit.enabled": true}), Actor: actor, MayManage: true, Now: t0})
	var vc *commercesettings.VersionConflictError
	if !errors.As(err, &vc) || vc.Current != 1 || vc.Expected != 0 {
		t.Fatalf("err = %v, want a VersionConflictError{Current:1, Expected:0}", err)
	}
	if !errors.Is(err, commercesettings.ErrVersionConflict) {
		t.Fatal("must match ErrVersionConflict")
	}
	if s.Policy().Credit.Enabled || s.Version() != 1 || len(s.PullEvents()) != 0 {
		t.Fatal("a stale save must change nothing")
	}
}

func TestChange_MatchingPatchIsANoOp(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	res, err := s.Change(commercesettings.ChangeInput{ExpectedVersion: 0, Changes: patch(t, map[string]any{"expiry.stop_months_before": 1}), Actor: actor, MayManage: true, Now: t0})
	if err != nil {
		t.Fatal(err)
	}
	if res.Changed || s.Version() != 0 || len(s.PullEvents()) != 0 {
		t.Fatalf("a patch equal to the current policy must not bump the version: %+v v%d", res, s.Version())
	}
}

func TestChange_TaxKeysNeedThePermissionAndAReason(t *testing.T) {
	t.Parallel()
	tax := patch(t, map[string]any{"invoice.round_off": "nearest_rupee"})

	s := fresh(t)
	_, err := s.Change(commercesettings.ChangeInput{ExpectedVersion: 0, Changes: tax, Actor: actor, MayManage: true, Reason: "per CA", Now: t0})
	var denied *commercesettings.TaxManageRequiredError
	if !errors.As(err, &denied) || len(denied.Keys) != 1 || denied.Keys[0] != "invoice.round_off" {
		t.Fatalf("without the tax permission: %v", err)
	}

	_, err = s.Change(commercesettings.ChangeInput{ExpectedVersion: 0, Changes: tax, Actor: actor, MayManage: true, MayManageTax: true, Now: t0})
	fe := commercepolicy.Fields(err)
	if fe == nil || fe["reason"][0] != commercepolicy.CodeRequired {
		t.Fatalf("a tax change without a reason: %v", err)
	}

	if _, err := s.Change(commercesettings.ChangeInput{ExpectedVersion: 0, Changes: tax, Actor: actor, MayManage: true, MayManageTax: true, Reason: "per CA", Now: t0}); err != nil {
		t.Fatalf("tax change with permission and reason: %v", err)
	}
	if s.Policy().Invoice.RoundOff != "nearest_rupee" {
		t.Fatal("not applied")
	}
}

func TestChange_FieldErrorsAreStableCodesAndChangeNothing(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	_, err := s.Change(commercesettings.ChangeInput{ExpectedVersion: 0, Changes: patch(t, map[string]any{"expiry.stop_months_before": -1}), Actor: actor, MayManage: true, Now: t0})
	fe := commercepolicy.Fields(err)
	if fe["expiry.stop_months_before"][0] != commercepolicy.CodeOutOfRange {
		t.Fatalf("err = %v", err)
	}
	if s.Version() != 0 {
		t.Fatal("refused patch must not bump")
	}
}

func TestChange_ReasonIsBounded(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	long := make([]byte, commercesettings.MaxReasonChars+1)
	for i := range long {
		long[i] = 'a'
	}
	_, err := s.Change(commercesettings.ChangeInput{ExpectedVersion: 0, Changes: patch(t, map[string]any{"credit.enabled": false}), Actor: actor, MayManage: true, Reason: string(long), Now: t0})
	if fe := commercepolicy.Fields(err); fe["reason"][0] != commercepolicy.CodeTooLong {
		t.Fatalf("err = %v", err)
	}
	_, err = s.Change(commercesettings.ChangeInput{ExpectedVersion: 0, Changes: patch(t, map[string]any{"credit.enabled": false}), Actor: actor, MayManage: true, Reason: "bad\x00reason", Now: t0})
	if fe := commercepolicy.Fields(err); fe["reason"][0] != commercepolicy.CodeInvalidCharacters {
		t.Fatalf("err = %v", err)
	}
}

func TestAddGSTRate_ListStartsEmptyAndGrows(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	if len(s.Policy().Tax.GSTRates) != 0 {
		t.Fatal("the company's list starts empty")
	}
	id := uuid.NewString()
	if err := s.AddGSTRate(commercesettings.AddGSTRateInput{
		ID: id, RateBps: 1800, Label: " GST 18% ", ConfirmedBy: "A. Mehta (CA)", ConfirmedOn: "2026-10-30",
		Reason: "per CA", Actor: actor, Now: t0,
	}); err != nil {
		t.Fatalf("AddGSTRate: %v", err)
	}
	rates := s.Policy().Tax.GSTRates
	if len(rates) != 1 || rates[0].ID != id || rates[0].Label != "GST 18%" || !rates[0].Active {
		t.Fatalf("rates = %+v", rates)
	}
	if s.Version() != 1 {
		t.Fatalf("a rate change is a policy change: version = %d", s.Version())
	}
	ev := s.PullEvents()[0].(commercesettings.PolicyChangedEvent)
	if diff := cmp.Diff([]string{"tax.gst_rates"}, ev.ChangedKeys); diff != "" || len(ev.Policy.Tax.GSTRates) != 1 {
		t.Fatalf("event must carry the whole policy with the rate: %+v %s", ev, diff)
	}
}

// GST 2.0 (from 22 September 2025): the list takes only the slabs 0, 5, 18 and 40%; the old 12% and 28%
// are refused with not_a_gst_slab.
func TestAddGSTRate_OnlyGST20Slabs(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	for _, bps := range []int{0, 500, 1800, 4000} {
		if err := s.AddGSTRate(commercesettings.AddGSTRateInput{ID: uuid.NewString(), RateBps: bps, Label: fmt.Sprintf("GST %d", bps),
			ConfirmedBy: "A", ConfirmedOn: "2026-10-30", Reason: "r", Actor: actor, Now: t0}); err != nil {
			t.Fatalf("slab %d refused: %v", bps, err)
		}
	}
	for _, bps := range []int{1200, 2800, 300} {
		err := s.AddGSTRate(commercesettings.AddGSTRateInput{ID: uuid.NewString(), RateBps: bps, Label: fmt.Sprintf("Old %d", bps),
			ConfirmedBy: "A", ConfirmedOn: "2026-10-30", Reason: "r", Actor: actor, Now: t0})
		if fe := commercepolicy.Fields(err); !slices.Contains(fe["rate_bps"], commercepolicy.CodeNotAGSTSlab) {
			t.Errorf("rate %d: err = %v, want not_a_gst_slab", bps, err)
		}
	}
}

func TestAddGSTRate_RefusalsAreFieldCodes(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	in := commercesettings.AddGSTRateInput{ID: uuid.NewString(), RateBps: 500, Label: "GST 5%", ConfirmedBy: "A", ConfirmedOn: "2026-10-30", Reason: "r", Actor: actor, Now: t0}
	if err := s.AddGSTRate(in); err != nil {
		t.Fatal(err)
	}
	dup := in
	dup.ID = uuid.NewString()
	dup.Label = "gst 5%"
	if fe := commercepolicy.Fields(s.AddGSTRate(dup)); fe["label"][0] != commercepolicy.CodeDuplicate {
		t.Fatalf("the same rate and label twice: %v", fe)
	}
	bad := in
	bad.ID = uuid.NewString()
	bad.RateBps = 20000
	bad.ConfirmedOn = "yesterday"
	fe := commercepolicy.Fields(s.AddGSTRate(bad))
	if fe["rate_bps"][0] != commercepolicy.CodeOutOfRange || fe["confirmed_on"][0] != commercepolicy.CodeInvalidFormat {
		t.Fatalf("fe = %v", fe)
	}
	noReason := in
	noReason.ID = uuid.NewString()
	noReason.RateBps = 1800
	noReason.Reason = ""
	if fe := commercepolicy.Fields(s.AddGSTRate(noReason)); fe["reason"][0] != commercepolicy.CodeRequired {
		t.Fatalf("a rate change is a tax change and needs a reason: %v", fe)
	}
}

func TestUpdateGSTRate_DeactivateNeverDelete(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	id := uuid.NewString()
	if err := s.AddGSTRate(commercesettings.AddGSTRateInput{ID: id, RateBps: 500, Label: "GST 5%", ConfirmedBy: "A", ConfirmedOn: "2026-10-30", Reason: "r", Actor: actor, Now: t0}); err != nil {
		t.Fatal(err)
	}
	s.PullEvents()
	off := false
	if err := s.UpdateGSTRate(commercesettings.UpdateGSTRateInput{ID: id, Active: &off, Reason: "rate retired", Actor: actor, Now: t0}); err != nil {
		t.Fatalf("UpdateGSTRate: %v", err)
	}
	rates := s.Policy().Tax.GSTRates
	if len(rates) != 1 || rates[0].Active || s.Version() != 2 {
		t.Fatalf("rates %+v version %d", rates, s.Version())
	}
	if err := s.UpdateGSTRate(commercesettings.UpdateGSTRateInput{ID: uuid.NewString(), Active: &off, Reason: "r", Actor: actor, Now: t0}); !errors.Is(err, commercesettings.ErrGSTRateNotFound) {
		t.Fatalf("unknown rate: %v", err)
	}
	again := s.Version()
	if err := s.UpdateGSTRate(commercesettings.UpdateGSTRateInput{ID: id, Active: &off, Reason: "r", Actor: actor, Now: t0}); err != nil || s.Version() != again {
		t.Fatalf("deactivating an inactive rate is a no-op: %v v%d", err, s.Version())
	}
}

func TestRepublish_EmitsTheCurrentVersionWithoutChangingIt(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	if err := s.Republish(t0); !errors.Is(err, commercesettings.ErrNothingToRepublish) {
		t.Fatalf("version 0 has nothing stored to republish: %v", err)
	}
	if err := s.Seed(t0, slabIDs()); err != nil {
		t.Fatal(err)
	}
	s.PullEvents()
	if err := s.Republish(t0); err != nil {
		t.Fatal(err)
	}
	evs := s.PullEvents()
	if len(evs) != 1 || s.Version() != 1 {
		t.Fatalf("events %d version %d", len(evs), s.Version())
	}
	if _, ok := evs[0].(commercesettings.PolicyRepublishedEvent); !ok {
		t.Fatalf("event = %T", evs[0])
	}
}

func TestChange_NonTaxKeysNeedTheManagePermission(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	// Holds only the tax permission: a non-tax key is refused, and it names the key.
	_, err := s.Change(commercesettings.ChangeInput{
		ExpectedVersion: 0, Changes: patch(t, map[string]any{"credit.enabled": false}),
		Actor: actor, MayManageTax: true, MayManage: false, Now: t0,
	})
	var denied *commercesettings.ManageRequiredError
	if !errors.As(err, &denied) || len(denied.Keys) != 1 || denied.Keys[0] != "credit.enabled" {
		t.Fatalf("a non-tax change without the manage permission: %v", err)
	}
	if s.Version() != 0 {
		t.Fatal("refused change must not bump the version")
	}
	// Holds manage only: a tax key is refused, a non-tax key passes.
	_, err = s.Change(commercesettings.ChangeInput{
		ExpectedVersion: 0, Changes: patch(t, map[string]any{"credit.enabled": false}),
		Actor: actor, MayManage: true, Now: t0,
	})
	if err != nil {
		t.Fatalf("manage-only holder changing a non-tax key: %v", err)
	}
}

func TestAddGSTRate_ConfirmationDateCannotBeInTheFuture(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	in := commercesettings.AddGSTRateInput{ID: uuid.NewString(), RateBps: 500, Label: "GST 5%", ConfirmedBy: "A", Reason: "r", Actor: actor, Now: t0}
	in.ConfirmedOn = "2026-11-03" // two days after t0 (2026-11-01 10:00 UTC)
	if fe := commercepolicy.Fields(s.AddGSTRate(in)); fe["confirmed_on"][0] != commercesettings.CodeInFuture {
		t.Fatalf("fe = %v", fe)
	}
	in.ConfirmedOn = "2026-11-02" // tomorrow in the company's zone
	if fe := commercepolicy.Fields(s.AddGSTRate(in)); len(fe["confirmed_on"]) == 0 {
		t.Fatalf("tomorrow must be refused, fe = %v", fe)
	}
	in.Now = time.Date(2026, 11, 1, 20, 0, 0, 0, time.UTC) // 01:30 on the 2nd for the company
	if err := s.AddGSTRate(in); err != nil {
		t.Fatalf("the company's today: %v", err)
	}
}

func TestAddGSTRate_ListIsCapped(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	for i := range commercesettings.MaxGSTRates {
		err := s.AddGSTRate(commercesettings.AddGSTRateInput{
			ID: uuid.NewString(), RateBps: commercepolicy.GSTSlabsBps()[i%4], Label: fmt.Sprintf("GST %d", i), ConfirmedBy: "A",
			ConfirmedOn: "2026-10-30", Reason: "r", Actor: actor, Now: t0,
		})
		if err != nil {
			t.Fatalf("rate %d: %v", i, err)
		}
	}
	err := s.AddGSTRate(commercesettings.AddGSTRateInput{
		ID: uuid.NewString(), RateBps: 500, Label: "GST one more", ConfirmedBy: "A", ConfirmedOn: "2026-10-30", Reason: "r", Actor: actor, Now: t0,
	})
	if fe := commercepolicy.Fields(err); fe["rate_bps"][0] != commercepolicy.CodeTooMany {
		t.Fatalf("the %dst rate: %v", commercesettings.MaxGSTRates+1, err)
	}
}

// Owner ruling 2026-11-25 (ADR 0073 addendum): a deleted (inactive) schedule class frees its label.
func TestScheduleClassLabels_AreUniqueAmongActiveClassesOnly(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	old := uuid.NewString()
	if err := s.AddScheduleClass(commercesettings.AddScheduleClassInput{ID: old, Label: "Controlled", Reason: "r", Actor: actor, Now: t0}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddScheduleClass(commercesettings.AddScheduleClassInput{ID: uuid.NewString(), Label: "controlled", Reason: "r", Actor: actor, Now: t0}); err == nil {
		t.Fatal("an active duplicate label must be refused")
	}
	if err := s.DeactivateScheduleClass(commercesettings.SetScheduleClassActiveInput{ID: old, Reason: "r", Actor: actor, Now: t0}); err != nil {
		t.Fatal(err)
	}
	fresh2 := uuid.NewString()
	if err := s.AddScheduleClass(commercesettings.AddScheduleClassInput{ID: fresh2, Label: "Controlled", Reason: "r", Actor: actor, Now: t0}); err != nil {
		t.Fatalf("a deleted class frees its label: %v", err)
	}
	if err := s.ReactivateScheduleClass(commercesettings.SetScheduleClassActiveInput{ID: old, Reason: "r", Actor: actor, Now: t0}); !errors.Is(err, commercesettings.ErrScheduleClassNameTaken) {
		t.Fatalf("reactivate over a taken label: %v, want ErrScheduleClassNameTaken", err)
	}
	// A rename onto a deleted class's label is fine; onto an active one is not.
	third := uuid.NewString()
	if err := s.AddScheduleClass(commercesettings.AddScheduleClassInput{ID: third, Label: "Other", Reason: "r", Actor: actor, Now: t0}); err != nil {
		t.Fatal(err)
	}
	if err := s.RenameScheduleClass(commercesettings.RenameScheduleClassInput{ID: third, Label: "Controlled", Reason: "r", Actor: actor, Now: t0}); err == nil {
		t.Fatal("renaming onto an active label must be refused")
	}
	if err := s.DeactivateScheduleClass(commercesettings.SetScheduleClassActiveInput{ID: fresh2, Reason: "r", Actor: actor, Now: t0}); err != nil {
		t.Fatal(err)
	}
	if err := s.RenameScheduleClass(commercesettings.RenameScheduleClassInput{ID: third, Label: "Controlled", Reason: "r", Actor: actor, Now: t0}); err != nil {
		t.Fatalf("renaming onto a deleted class's label: %v", err)
	}
	if err := s.ReactivateScheduleClass(commercesettings.SetScheduleClassActiveInput{ID: old, Reason: "r", Actor: actor, Now: t0}); !errors.Is(err, commercesettings.ErrScheduleClassNameTaken) {
		t.Fatalf("still taken: %v", err)
	}
}

// A new company starts with the statutory GST rates (owner, 2026-12-11): the four GST 2.0 slabs
// (in force from 22 Sep 2025), active, under the ids the caller gives, in the seeded first version and
// its one event; the removed 12% and 28% never. A slab without a valid id is refused, nothing seeded.
func TestSeed_StartsWithTheStatutoryGSTRates(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	ids := slabIDs()
	if err := s.Seed(t0, ids); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	rates := s.Policy().Tax.GSTRates
	var bps []int
	for _, r := range rates {
		bps = append(bps, r.RateBps)
		if !r.Active || r.ConfirmedOn != "2025-09-22" || r.ConfirmedBy == "" || r.ID != ids[r.RateBps] {
			t.Errorf("seeded rate %+v: want active, confirmed on 2025-09-22, named, under the given id", r)
		}
	}
	if !slices.Equal(bps, []int{0, 500, 1800, 4000}) {
		t.Fatalf("seeded slabs = %v, want 0, 500, 1800, 4000 (never 1200 or 2800)", bps)
	}
	var labels []string
	for _, r := range rates {
		labels = append(labels, r.Label)
	}
	if want := []string{"GST 0%", "GST 5%", "GST 18%", "GST 40%"}; !slices.Equal(labels, want) {
		t.Fatalf("labels = %v, want %v", labels, want)
	}
	evs := s.PullEvents()
	if pc, ok := evs[0].(commercesettings.PolicyChangedEvent); !ok || len(evs) != 1 || len(pc.Policy.Tax.GSTRates) != 4 || s.Version() != 1 {
		t.Fatalf("the seeded version carries the rates in its one event: %+v", evs)
	}
	if err := s.Seed(t0, ids); !errors.Is(err, commercesettings.ErrAlreadySeeded) {
		t.Fatalf("a replayed seed = %v, want ErrAlreadySeeded", err)
	}
	if len(s.Policy().Tax.GSTRates) != 4 {
		t.Fatal("a replayed seed adds nothing")
	}

	missing := slabIDs()
	delete(missing, 1800)
	bad := slabIDs()
	bad[500] = "not-a-uuid"
	for name, ids := range map[string]map[int]string{"a slab without an id": missing, "an id that is not a uuid": bad} {
		s := fresh(t)
		if err := s.Seed(t0, ids); !errors.Is(err, commercesettings.ErrInvalid) || s.Version() != 0 {
			t.Fatalf("%s: Seed = %v at version %d, want ErrInvalid and nothing seeded", name, err, s.Version())
		}
	}
}

// slabIDs gives each GST 2.0 slab a fixed rate id.
func slabIDs() map[int]string {
	return map[int]string{
		0: "0197a2c0-0000-7000-8000-000000000000", 500: "0197a2c0-0000-7000-8000-000000000500",
		1800: "0197a2c0-0000-7000-8000-000000001800", 4000: "0197a2c0-0000-7000-8000-000000004000",
	}
}

// Review I1 / m1: a prefix change is judged against what the series printed this financial year.
func TestChange_ADocPrefixIsJudgedAgainstTheIssuedSeries(t *testing.T) {
	t.Parallel()
	t.Run("a prefix the series has no room for", func(t *testing.T) {
		t.Parallel()
		s := fresh(t)
		_, err := s.Change(commercesettings.ChangeInput{
			Changes: patch(t, map[string]any{"doc.invoice_prefix": "TAX1"}), Actor: actor, MayManage: true, Now: t0,
			Series: commercepolicy.IssuedSeries{InvoiceLastSerial: 99_999},
		})
		if got := commercepolicy.Fields(err)["doc.invoice_prefix"]; !slices.Equal(got, []string{commercepolicy.CodeSeriesTooLong}) {
			t.Fatalf("err = %v, want series_too_long on doc.invoice_prefix", err)
		}
		if s.Version() != 0 {
			t.Fatal("refused patch must not bump")
		}
	})
	t.Run("a prefix the other series printed", func(t *testing.T) {
		t.Parallel()
		s := fresh(t)
		_, err := s.Change(commercesettings.ChangeInput{
			Changes: patch(t, map[string]any{"doc.credit_note_prefix": "TAX"}), Actor: actor, MayManage: true, Now: t0,
			Series: commercepolicy.IssuedSeries{InvoicePrefixes: []string{"TAX"}},
		})
		if got := commercepolicy.Fields(err)["doc.credit_note_prefix"]; !slices.Equal(got, []string{commercepolicy.CodeDuplicate}) {
			t.Fatalf("err = %v, want duplicate on doc.credit_note_prefix", err)
		}
	})
	t.Run("a prefix that fits and was never printed", func(t *testing.T) {
		t.Parallel()
		s := fresh(t)
		_, err := s.Change(commercesettings.ChangeInput{
			Changes: patch(t, map[string]any{"doc.invoice_prefix": "TAX"}), Actor: actor, MayManage: true, MayManageTax: true, Reason: "new series name", Now: t0,
			Series: commercepolicy.IssuedSeries{InvoiceLastSerial: 99_999, CreditNotePrefixes: []string{"CDN"}},
		})
		if err != nil || s.Policy().Doc.InvoicePrefix != "TAX" {
			t.Fatalf("err = %v prefix %q", err, s.Policy().Doc.InvoicePrefix)
		}
	})
}

// Changing only the schedule is a change (new version); an absent schedule keeps it; a schedule
// outside H, H1 and X is refused.
func TestScheduleClassPrescriptionSchedule_IsChosenAndChanged(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	id := uuid.NewString()
	add := commercesettings.AddScheduleClassInput{ID: id, Label: "Sch. H1 drugs", PrescriptionSchedule: drugschedule.OTC, Reason: "r", Actor: actor, Now: t0}
	if fe := commercepolicy.Fields(s.AddScheduleClass(add)); !slices.Contains(fe["prescription_schedule"], commercepolicy.CodeNotAnOption) {
		t.Fatalf("otc: %v", fe)
	}
	add.PrescriptionSchedule = drugschedule.ScheduleH1
	if err := s.AddScheduleClass(add); err != nil {
		t.Fatal(err)
	}
	of := func() drugschedule.Schedule {
		c, _ := s.Policy().DrugSchedule.ScheduleClassByID(id)
		return c.PrescriptionSchedule
	}
	rename := commercesettings.RenameScheduleClassInput{ID: id, Label: "Renamed", Reason: "r", Actor: actor, Now: t0}
	if err := s.RenameScheduleClass(rename); err != nil || of() != drugschedule.ScheduleH1 {
		t.Fatalf("absent schedule: %v, %q", err, of())
	}
	before, none := s.Version(), drugschedule.Schedule("")
	rename.PrescriptionSchedule = &none
	if err := s.RenameScheduleClass(rename); err != nil || of() != "" || s.Version() == before {
		t.Fatalf("clear: %v, %q, version %d", err, of(), s.Version())
	}
}
