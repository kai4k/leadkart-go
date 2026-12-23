package listregistry

import (
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/gststate"
)

// A saved view keeps the closed, dated, numeric and record filters of the web's sales and lead
// lists; a typed text, a member id and a phone number still have no key or kind to sit in.
func TestSavedViewKeys_SalesAndLeadFilters(t *testing.T) {
	t.Parallel()
	if err := Seal(); err != nil {
		t.Fatalf("Seal: %v", err)
	}
	keys, err := SavedViewKeys()
	if err != nil {
		t.Fatalf("SavedViewKeys: %v", err)
	}
	const id = "0190a000-0000-7000-8000-0000000000a1"
	const typed = "Ravi 9876543210"
	var (
		dates   = sample{[]string{"2026-12-20"}, []string{"20-12-2026", "", typed}}
		amounts = sample{[]string{"0", "1000000000", "5999999999"}, []string{"-1", "01", "1.5", "6000000000", "9876543210", "919876543210", typed}}
		flags   = sample{[]string{"true", "false"}, []string{"", "yes", typed}}
		ids     = sample{[]string{id}, []string{"", "none", typed}}
	)
	oneOf := func(values string) sample {
		return sample{strings.Fields(values), []string{"", "bogus", typed, id}}
	}
	placed := map[string]sample{"placed_from": dates, "placed_to": dates, "amount_min": amounts, "amount_max": amounts}
	for list, want := range map[string]map[string]sample{
		"orders.orders": with(placed, map[string]sample{
			"status": oneOf("quotation_draft quotation_approved token_paid confirmed packed invoiced dispatching dispatched delivered complete cancelled"),
			"stock":  oneOf("short"), "invoiced": flags, "dispatched": flags,
		}),
		"orders.quotations": with(placed, map[string]sample{"status": oneOf("draft approved rejected"), "needs_approval": flags}),
		"orders.receivables": {
			"status":      oneOf("not_due due_soon due_today overdue"),
			"bucket":      oneOf("not_due 1-30 31-60 61-90 90+"),
			"missing":     oneOf("bill_number"),
			"issued_from": dates, "issued_to": dates, "outstanding_min": amounts, "outstanding_max": amounts,
			"cheque_in_hand": flags,
		},
		"orders.customer_accounts": {"hold": oneOf("auto on off"), "over_limit": flags, "has_overdue": flags},
		"orders.cheques":           {"cheque_from": dates, "cheque_to": dates, "amount_min": amounts, "amount_max": amounts},
		"orders.deposit_slips":     {"bank_account": ids, "state": oneOf("draft deposited"), "date_from": dates, "date_to": dates},
		"orders.approvals":         {"created_from": dates, "created_to": dates},
	} {
		got := keys[list].URL
		if len(got) != len(want) {
			t.Errorf("%s: %d url keys, want %d", list, len(got), len(want))
		}
		for name, s := range want {
			check(t, list, name, got, s)
		}
	}
	leads := keys["crm.leads"].URL
	check(t, "crm.leads", "missing", leads, oneOf("phone pincode address state_code owner"))
	check(t, "crm.leads", "handover", leads, ids)
	// The other closed list crm.leads already stores still holds every current state.
	for _, st := range gststate.Current() {
		check(t, "crm.leads", "state", leads, sample{accept: []string{st.GSTCode}})
	}
}

type sample struct{ accept, refuse []string }

func with(base, more map[string]sample) map[string]sample {
	for k, v := range base {
		more[k] = v
	}
	return more
}

func check[K interface{ Accepts(string) bool }](t *testing.T, list, name string, url map[string]K, s sample) {
	t.Helper()
	kind, ok := url[name]
	if !ok {
		t.Errorf("%s: %q is not storable", list, name)
		return
	}
	for _, v := range s.accept {
		if !kind.Accepts(v) {
			t.Errorf("%s %s: refused %q", list, name, v)
		}
	}
	for _, v := range s.refuse {
		if kind.Accepts(v) {
			t.Errorf("%s %s: accepted %q", list, name, v)
		}
	}
}
