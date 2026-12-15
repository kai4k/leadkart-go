package settlement_test

import (
	"encoding/base64"
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/leadkart/leadkart-go/internal/common/settlement"
)

const (
	partyA = "11111111-1111-1111-1111-111111111111"
	partyB = "22222222-2222-2222-2222-222222222222"
)

func stateFor(t *testing.T, id string) settlement.PartyState {
	t.Helper()
	return settlement.PartyState{
		PartyID: id,
		Credits: []settlement.Credit{{ID: "c1", BillDate: day(t, "2026-01-01"), CreditPaise: 500}},
		Bills:   []settlement.OpenBill{{ID: "b1", DueOn: day(t, "2026-02-01"), BillDate: day(t, "2026-01-01"), OutstandingPaise: 600}},
	}
}

func TestPartyDigest_ChangesWithAnyAmountOrDate(t *testing.T) {
	t.Parallel()
	base := settlement.PartyDigest(stateFor(t, partyA))
	if base != settlement.PartyDigest(stateFor(t, partyA)) {
		t.Fatal("digest not deterministic")
	}
	muts := map[string]func(*settlement.PartyState){
		"credit amount": func(s *settlement.PartyState) { s.Credits[0].CreditPaise++ },
		"credit date":   func(s *settlement.PartyState) { s.Credits[0].BillDate = s.Credits[0].BillDate.AddDate(0, 0, 1) },
		"credit id":     func(s *settlement.PartyState) { s.Credits[0].ID = "c9" },
		"bill amount":   func(s *settlement.PartyState) { s.Bills[0].OutstandingPaise++ },
		"bill due":      func(s *settlement.PartyState) { s.Bills[0].DueOn = s.Bills[0].DueOn.AddDate(0, 0, 1) },
		"bill date":     func(s *settlement.PartyState) { s.Bills[0].BillDate = s.Bills[0].BillDate.AddDate(0, 0, 1) },
		"extra bill": func(s *settlement.PartyState) {
			s.Bills = append(s.Bills, settlement.OpenBill{ID: "b2", OutstandingPaise: 1})
		},
		"credit moved to bills": func(s *settlement.PartyState) { s.Credits = nil },
	}
	for name, m := range muts {
		s := stateFor(t, partyA)
		m(&s)
		if settlement.PartyDigest(s) == base {
			t.Errorf("%s did not change the digest", name)
		}
	}
	// Row order does not matter.
	a := stateFor(t, partyA)
	a.Bills = append(a.Bills, settlement.OpenBill{ID: "b0", DueOn: day(t, "2026-01-01"), BillDate: day(t, "2026-01-01"), OutstandingPaise: 5})
	b := a
	b.Bills = []settlement.OpenBill{a.Bills[1], a.Bills[0]}
	if settlement.PartyDigest(a) != settlement.PartyDigest(b) {
		t.Error("digest depends on row order")
	}
}

func TestFingerprint_RoundTripsAndIsOrderIndependent(t *testing.T) {
	t.Parallel()
	a, b := stateFor(t, partyA), stateFor(t, partyB)
	b.Credits[0].CreditPaise = 70
	fp := settlement.Fingerprint([]settlement.PartyState{a, b})
	if fp != settlement.Fingerprint([]settlement.PartyState{b, a}) {
		t.Fatal("fingerprint depends on party order")
	}
	got, err := settlement.ParseFingerprint(fp)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][8]byte{partyA: settlement.PartyDigest(a), partyB: settlement.PartyDigest(b)}
	if d := cmp.Diff(want, got); d != "" {
		t.Fatal(d)
	}
}

func TestParseFingerprint_Rejects(t *testing.T) {
	t.Parallel()
	enc := func(n int) string { return "v1." + base64.RawURLEncoding.EncodeToString(make([]byte, n)) }
	for name, fp := range map[string]string{
		"empty":    "",
		"prefix":   "v2.x",
		"base64":   "v1.!!",
		"23 bytes": enc(23),
		"25 bytes": enc(25),
	} {
		if _, err := settlement.ParseFingerprint(fp); !errors.Is(err, settlement.ErrInvalidFingerprint) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if _, err := settlement.ParseFingerprint(enc(48)); err != nil {
		t.Errorf("48 bytes: %v", err)
	}
}
