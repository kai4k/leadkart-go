package leadaccount_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
)

var (
	tenantID = leadaccount.TenantID("0190a000-0000-7000-8000-0000000000a1")
	staffID  = "0190a000-0000-7000-8000-0000000000b1"
	// 2026-12-17 12:00 IST
	noon = time.Date(2026, 12, 17, 6, 30, 0, 0, time.UTC)
)

func newAccount(t *testing.T) *leadaccount.LeadAccount {
	t.Helper()
	a, err := leadaccount.NewForTenant(tenantID, "Acme Pharma", "acme-pharma", noon)
	if err != nil {
		t.Fatalf("NewForTenant: %v", err)
	}
	return a
}

func complimentary(t *testing.T, a *leadaccount.LeadAccount, allowance *int, endsOn *time.Time, dailyCap *int) {
	t.Helper()
	e, err := leadaccount.NewEntitlement(leadaccount.ModeComplimentary, allowance, endsOn, dailyCap, leadaccount.BusinessDay(noon))
	if err != nil {
		t.Fatalf("NewEntitlement: %v", err)
	}
	if err := a.ChangeEntitlement(e, staffID, "pilot", noon); err != nil {
		t.Fatalf("ChangeEntitlement: %v", err)
	}
}

func charge(t *testing.T, a *leadaccount.LeadAccount, at time.Time) (leadaccount.Charge, error) {
	t.Helper()
	return a.Charge(uuid.NewString(), 50000, at)
}

func TestNewForTenant_PaidAndEmpty(t *testing.T) {
	t.Parallel()
	a := newAccount(t)
	if a.Entitlement().Mode != leadaccount.ModePaid || a.BalancePaisa() != 0 || a.AllowanceUsed() != 0 {
		t.Fatalf("new account must be paid and empty: %+v", a.Entitlement())
	}
	for _, bad := range []struct{ id, name, slug string }{{"nope", "A", "a"}, {string(tenantID), "", "a"}, {string(tenantID), "A", " "}} {
		if _, err := leadaccount.NewForTenant(leadaccount.TenantID(bad.id), bad.name, bad.slug, noon); !errors.Is(err, leadaccount.ErrInvalid) {
			t.Errorf("NewForTenant(%+v) = %v, want ErrInvalid", bad, err)
		}
	}
}

func TestSetEntitlement_RecordsWhoAndWhy(t *testing.T) {
	t.Parallel()
	a := newAccount(t)
	complimentary(t, a, intp(10), nil, nil)
	evs := a.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("events = %d, want 1", len(evs))
	}
	ev := evs[0].(leadaccount.EntitlementSetEvent)
	if ev.SetBy != staffID || ev.Reason != "pilot" || ev.Entitlement.Mode != leadaccount.ModeComplimentary {
		t.Fatalf("event = %+v", ev)
	}
	if a.EntitlementSetBy() != staffID || a.EntitlementSetAt() == nil {
		t.Fatal("who and when must be kept on the account")
	}
	err := a.ChangeEntitlement(leadaccount.Entitlement{Mode: leadaccount.ModePaid}, staffID, " ", noon)
	if fe, ok := fieldcheck.Of(err); !errors.Is(err, leadaccount.ErrInvalid) || !ok || fe.Field != "reason" {
		t.Errorf("blank reason = %v, want ErrInvalid", err)
	}
	if err := a.ChangeEntitlement(leadaccount.Entitlement{Mode: leadaccount.ModePaid}, "", "r", noon); !errors.Is(err, leadaccount.ErrInvalid) {
		t.Errorf("no operator = %v, want ErrInvalid", err)
	}
}

func TestCharge_ComplimentaryWithinAllowance(t *testing.T) {
	t.Parallel()
	a := newAccount(t)
	complimentary(t, a, intp(3), nil, nil)
	got, err := charge(t, a, noon)
	if err != nil {
		t.Fatalf("Charge: %v", err)
	}
	if got.Mode != leadaccount.ModeComplimentary || got.AmountPaisa != 0 || got.ListPricePaisa != 50000 {
		t.Fatalf("charge = %+v: free, list price kept", got)
	}
	if a.AllowanceUsed() != 1 || got.AllowanceLeft == nil || *got.AllowanceLeft != 2 {
		t.Fatalf("used %d left %v, want 1 and 2", a.AllowanceUsed(), got.AllowanceLeft)
	}
	entries := a.PullEntries()
	if len(entries) != 1 || entries[0].Kind != leadaccount.EntryComplimentaryUse || entries[0].AllowanceUsedAfter != 1 || entries[0].ListPricePaisa != 50000 {
		t.Fatalf("entries = %+v", entries)
	}
}

func TestCharge_AllowanceExhausted(t *testing.T) {
	t.Parallel()
	a := newAccount(t)
	complimentary(t, a, intp(1), nil, nil)
	if _, err := charge(t, a, noon); err != nil {
		t.Fatalf("first: %v", err)
	}
	_, err := charge(t, a, noon)
	if !errors.Is(err, leadaccount.ErrAllowanceExhausted) || leadaccount.CodeOf(err) != "allowance_exhausted" {
		t.Fatalf("second = %v, want allowance_exhausted", err)
	}
	if a.AllowanceUsed() != 1 || len(a.PullEntries()) != 1 {
		t.Fatal("a refusal changes nothing")
	}
}

func TestCharge_DailyCapCountsIstBusinessDay(t *testing.T) {
	t.Parallel()
	a := newAccount(t)
	complimentary(t, a, nil, nil, intp(1))
	// 23:30 IST on the 17th and 00:10 IST on the 18th: two IST days, one UTC day.
	late := time.Date(2026, 12, 17, 18, 0, 0, 0, time.UTC)
	after := time.Date(2026, 12, 17, 18, 40, 0, 0, time.UTC)
	got, err := charge(t, a, late)
	if err != nil || !got.DailyCapReached {
		t.Fatalf("first = %+v, %v: the last of the cap says so", got, err)
	}
	if _, err := charge(t, a, late.Add(time.Minute)); !errors.Is(err, leadaccount.ErrDailyCapReached) {
		t.Fatalf("same IST day = %v, want daily_cap_reached", err)
	}
	if _, err := charge(t, a, after); err != nil {
		t.Fatalf("next IST day must reset the cap: %v", err)
	}
	if a.UsedTodayAt(after) != 1 || a.UsedTodayAt(late) != 0 {
		t.Fatalf("used today at after=%d at late=%d, want 1 and 0 (a day other than the counted one reads 0)", a.UsedTodayAt(after), a.UsedTodayAt(late))
	}
}

func TestCharge_EndsOnIsInclusive(t *testing.T) {
	t.Parallel()
	a := newAccount(t)
	complimentary(t, a, nil, dayp(2026, 12, 17), nil)
	if _, err := charge(t, a, noon); err != nil {
		t.Fatalf("on the end date: %v", err)
	}
	next := noon.Add(24 * time.Hour)
	if _, err := charge(t, a, next); !errors.Is(err, leadaccount.ErrEntitlementEnded) {
		t.Fatalf("day after = %v, want entitlement_ended", err)
	}
}

func TestCharge_Unlimited(t *testing.T) {
	t.Parallel()
	a := newAccount(t)
	complimentary(t, a, nil, nil, nil)
	for range 5 {
		got, err := charge(t, a, noon)
		if err != nil || got.AllowanceLeft != nil || got.AllowanceTotal != nil {
			t.Fatalf("unlimited charge = %+v, %v", got, err)
		}
	}
	if a.AllowanceUsed() != 5 {
		t.Fatalf("used = %d, want 5", a.AllowanceUsed())
	}
}

func TestCharge_PaidModeUnavailable(t *testing.T) {
	t.Parallel()
	a := newAccount(t)
	_, err := charge(t, a, noon)
	if !errors.Is(err, leadaccount.ErrPaidModeUnavailable) || leadaccount.CodeOf(err) != "paid_mode_unavailable" {
		t.Fatalf("paid charge = %v, want paid_mode_unavailable", err)
	}
	if len(a.PullEntries()) != 0 || a.BalancePaisa() != 0 {
		t.Fatal("a refusal changes nothing")
	}
}

func TestCharge_RefusesAMalformedPurchase(t *testing.T) {
	t.Parallel()
	a := newAccount(t)
	complimentary(t, a, nil, nil, nil)
	if _, err := a.Charge("not-a-uuid", 1, noon); !errors.Is(err, leadaccount.ErrInvalid) {
		t.Errorf("bad id = %v", err)
	}
	if _, err := a.Charge(uuid.NewString(), -1, noon); !errors.Is(err, leadaccount.ErrInvalid) {
		t.Errorf("negative price = %v", err)
	}
}

func TestRename_KeepsSlug(t *testing.T) {
	t.Parallel()
	a := newAccount(t)
	a.Rename("  Acme Pharma Pvt  ")
	a.Rename(" ")
	if a.CompanyName() != "Acme Pharma Pvt" || a.CompanySlug() != "acme-pharma" {
		t.Fatalf("name %q slug %q", a.CompanyName(), a.CompanySlug())
	}
}

func TestAnswer_ChargesWithinTheAllowance(t *testing.T) {
	t.Parallel()
	a := newAccount(t)
	complimentary(t, a, intp(1), nil, nil)
	ans, err := a.Answer(uuid.NewString(), 50000, noon)
	if err != nil || ans.Declined() || ans.Charge.Mode != leadaccount.ModeComplimentary {
		t.Fatalf("answer = %+v, %v; want a complimentary charge", ans, err)
	}
	if es := a.PullEntries(); len(es) != 1 || es[0].Kind != leadaccount.EntryComplimentaryUse {
		t.Fatalf("entries = %+v, want one complimentary use", es)
	}
}

func TestAnswer_DeclineIsRecordedInTheLedgerAndChangesNothingElse(t *testing.T) {
	t.Parallel()
	a := newAccount(t)
	complimentary(t, a, intp(1), nil, nil)
	if _, err := charge(t, a, noon); err != nil {
		t.Fatal(err)
	}
	a.PullEntries()
	purchase := uuid.NewString()
	ans, err := a.Answer(purchase, 50000, noon)
	if err != nil || !ans.Declined() || ans.DeclinedCode != "allowance_exhausted" {
		t.Fatalf("answer = %+v, %v; want a decline allowance_exhausted", ans, err)
	}
	es := a.PullEntries()
	if len(es) != 1 || es[0].Kind != leadaccount.EntryDeclined || es[0].Code != "allowance_exhausted" || es[0].PurchaseID != purchase ||
		es[0].AmountPaisa != 0 || es[0].ListPricePaisa != 50000 {
		t.Fatalf("entries = %+v, want one declined entry of 0 paisa with the code", es)
	}
	if a.AllowanceUsed() != 1 || a.BalancePaisa() != 0 || es[0].AllowanceUsedAfter != 1 || es[0].BalanceAfterPaisa != 0 {
		t.Error("a decline leaves the balance and the allowance as they were")
	}
}

func TestAnswer_AMalformedPurchaseIsAnErrorNotADecline(t *testing.T) {
	t.Parallel()
	a := newAccount(t)
	if _, err := a.Answer("not-a-uuid", 1, noon); !errors.Is(err, leadaccount.ErrInvalid) {
		t.Fatalf("got %v, want ErrInvalid", err)
	}
	if len(a.PullEntries()) != 0 {
		t.Error("nothing is recorded for a malformed request")
	}
}

// A worker whose clock reads earlier than the last charge (two workers, a skew) never starts the business day again:
// the day moves forward only, so the cap of the later day still counts.
func TestCharge_TheBusinessDayOnlyMovesForward(t *testing.T) {
	t.Parallel()
	a := newAccount(t)
	complimentary(t, a, nil, nil, intp(1))
	later := time.Date(2026, 12, 17, 18, 40, 0, 0, time.UTC) // the 18th, IST
	earlier := later.Add(-time.Hour)                         // still the 17th, IST
	if _, err := charge(t, a, later); err != nil {
		t.Fatal(err)
	}
	if _, err := charge(t, a, earlier); !errors.Is(err, leadaccount.ErrDailyCapReached) {
		t.Fatalf("a clock behind the recorded day = %v, want daily_cap_reached", err)
	}
	if !a.UsedOn().Equal(leadaccount.BusinessDay(later)) {
		t.Errorf("used_on went back to %v", a.UsedOn())
	}
}
