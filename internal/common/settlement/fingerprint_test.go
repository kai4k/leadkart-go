package settlement_test

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"testing"
	"time"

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

func mustFingerprint(t *testing.T, ps ...settlement.PartyState) string {
	t.Helper()
	fp, err := settlement.Fingerprint(ps)
	if err != nil {
		t.Fatal(err)
	}
	return fp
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
		"credit dropped": func(s *settlement.PartyState) { s.Credits = nil },
		"credit row becomes a bill row": func(s *settlement.PartyState) {
			c := s.Credits[0]
			s.Credits = nil
			s.Bills = append(s.Bills, settlement.OpenBill{ID: c.ID, BillDate: c.BillDate, OutstandingPaise: c.CreditPaise})
		},
		"zero time vs 1970": func(s *settlement.PartyState) { s.Bills[0].DueOn = time.Time{} },
	}
	for name, m := range muts {
		s := stateFor(t, partyA)
		m(&s)
		if settlement.PartyDigest(s) == base {
			t.Errorf("%s did not change the digest", name)
		}
	}
	z, e := stateFor(t, partyA), stateFor(t, partyA)
	z.Bills[0].DueOn, e.Bills[0].DueOn = time.Time{}, time.Unix(0, 0).UTC()
	if settlement.PartyDigest(z) == settlement.PartyDigest(e) {
		t.Error("zero time and 1970-01-01 hash alike")
	}
}

func TestPartyDigest_RowOrderDoesNotMatter(t *testing.T) {
	t.Parallel()
	a := stateFor(t, partyA)
	a.Bills = append(a.Bills, settlement.OpenBill{ID: "b0", DueOn: day(t, "2026-01-01"), BillDate: day(t, "2026-01-01"), OutstandingPaise: 5})
	a.Credits = append(a.Credits, settlement.Credit{ID: "c0", BillDate: day(t, "2026-01-01"), CreditPaise: 9})
	b := a
	b.Bills = []settlement.OpenBill{a.Bills[1], a.Bills[0]}
	b.Credits = []settlement.Credit{a.Credits[1], a.Credits[0]}
	if settlement.PartyDigest(a) != settlement.PartyDigest(b) {
		t.Error("digest depends on row order")
	}
}

// The encoding is pinned: a change here invalidates every outstanding preview.
func TestGolden_DigestAndFingerprint(t *testing.T) {
	t.Parallel()
	s := stateFor(t, partyA)
	d := settlement.PartyDigest(s)
	if got := hex.EncodeToString(d[:]); got != goldenDigest {
		t.Errorf("digest = %s", got)
	}
	if got := mustFingerprint(t, s); got != goldenFingerprint {
		t.Errorf("fingerprint = %s", got)
	}
}

func TestFingerprint_RoundTripsAndIsOrderIndependent(t *testing.T) {
	t.Parallel()
	a, b := stateFor(t, partyA), stateFor(t, partyB)
	b.Credits[0].CreditPaise = 70
	fp := mustFingerprint(t, a, b)
	if fp != mustFingerprint(t, b, a) {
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

func TestFingerprint_RefusesBadPartyIDs(t *testing.T) {
	t.Parallel()
	for name, id := range map[string]string{
		"empty":         "",
		"not a uuid":    "party-1",
		"upper case":    "AAAAAAAA-AAAA-AAAA-AAAA-AAAAAAAAAAAA",
		"no hyphens":    "11111111111111111111111111111111",
		"stray hyphens": "11-111111111111111111111111111111-11",
		"non hex":       "1111111g-1111-1111-1111-111111111111",
	} {
		if _, err := settlement.Fingerprint([]settlement.PartyState{stateFor(t, id)}); !errors.Is(err, settlement.ErrInvalidPartyID) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	_, err := settlement.Fingerprint([]settlement.PartyState{stateFor(t, partyA), stateFor(t, partyA)})
	if !errors.Is(err, settlement.ErrInvalidPartyID) {
		t.Errorf("duplicate: err = %v", err)
	}
}

func TestParseFingerprint_Rejects(t *testing.T) {
	t.Parallel()
	enc := func(b []byte) string { return "v1." + base64.RawURLEncoding.EncodeToString(b) }
	a := make([]byte, 24)
	b := make([]byte, 24)
	b[0] = 1
	for name, fp := range map[string]string{
		"empty":     "",
		"prefix":    "v2.x",
		"base64":    "v1.!!",
		"23 bytes":  enc(make([]byte, 23)),
		"25 bytes":  enc(make([]byte, 25)),
		"duplicate": enc(append(append([]byte{}, a...), a...)),
	} {
		if _, err := settlement.ParseFingerprint(fp); !errors.Is(err, settlement.ErrInvalidFingerprint) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if m, err := settlement.ParseFingerprint(enc(append(append([]byte{}, a...), b...))); err != nil || len(m) != 2 {
		t.Errorf("two parties: %v %v", m, err)
	}
	if m, err := settlement.ParseFingerprint("v1."); err != nil || len(m) != 0 {
		t.Errorf("empty body: %v %v", m, err)
	}
}

const (
	goldenDigest      = "fce8122f84de20bf"
	goldenFingerprint = "v1.EREREREREREREREREREREfzoEi-E3iC_"
)
