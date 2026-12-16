package payment_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment/paymenttest"
)

func fixedNow() time.Time { return time.Date(2026, 5, 26, 12, 0, 0, 0, time.UTC) }

func sampleNewInput(t *testing.T) payment.NewInput {
	t.Helper()
	return payment.NewInput{
		ID:                   payment.ID(ids.NewV7().String()),
		TenantID:             tenant.ID(ids.NewV7().String()),
		OrderID:              order.ID(ids.NewV7().String()),
		Kind:                 payment.KindFull,
		Method:               payment.MethodCheque,
		AmountPaise:          50000,
		ExternalReference:    "UPI-REF-001",
		Notes:                "10% token",
		ReceivedAt:           fixedNow(),
		RecordedAt:           fixedNow().Add(time.Minute),
		RecordedByMembership: membership.ID(ids.NewV7().String()),
		ChequeID:             ids.NewV7().String(),
		ChequePresentation:   1,
	}
}

// A receipt by cheque is written only by the cheque's clearance (it carries the cheque id): recorded by
// hand it would count uncleared money as received (RCV-I13). A refund paid out by cheque is fine.
func TestPayment_ChequeReceiptsComeFromTheRegister(t *testing.T) {
	t.Parallel()
	for _, kind := range []payment.Kind{payment.KindFull} {
		in := sampleNewInput(t)
		in.Kind, in.Method, in.ChequeID, in.ChequePresentation = kind, payment.MethodCheque, "", 0
		if _, err := payment.New(in); !errors.Is(err, payment.ErrChequeUseRegister) {
			t.Fatalf("%s by cheque by hand: err = %v", kind, err)
		}
		in.ChequeID, in.ChequePresentation = ids.NewV7().String(), 1
		if _, err := payment.New(in); err != nil {
			t.Fatalf("%s written by a clearance: %v", kind, err)
		}
	}
	refund := sampleNewInput(t)
	refund.Kind, refund.Method = payment.KindRefund, payment.MethodCheque
	if _, err := payment.New(refund); err != nil {
		t.Fatalf("a refund paid by cheque: %v", err)
	}
}

func TestPayment_New_HappyPath(t *testing.T) {
	t.Parallel()
	p, err := payment.New(sampleNewInput(t))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if p.Kind() != payment.KindFull {
		t.Errorf("kind=%s", p.Kind())
	}
	if p.AmountPaise() != 50000 {
		t.Errorf("amount=%d", p.AmountPaise())
	}
	if p.ExternalReference() != "UPI-REF-001" {
		t.Errorf("ref=%s", p.ExternalReference())
	}
}

func TestPayment_New_RejectsInvalid(t *testing.T) {
	t.Parallel()
	base := sampleNewInput(t)
	cases := []struct {
		name string
		mod  func(*payment.NewInput)
	}{
		{"zero id", func(in *payment.NewInput) { in.ID = "" }},
		{"zero tenant", func(in *payment.NewInput) { in.TenantID = "" }},
		{"zero order", func(in *payment.NewInput) { in.OrderID = "" }},
		{"bad kind", func(in *payment.NewInput) { in.Kind = "nonsense" }},
		{"bad method", func(in *payment.NewInput) { in.Method = "btc" }},
		{"zero amount", func(in *payment.NewInput) { in.AmountPaise = 0 }},
		{"negative amount", func(in *payment.NewInput) { in.AmountPaise = -1 }},
		{"zero received at", func(in *payment.NewInput) { in.ReceivedAt = time.Time{} }},
		{"zero recorded at", func(in *payment.NewInput) { in.RecordedAt = time.Time{} }},
		{"recorded before received", func(in *payment.NewInput) {
			in.RecordedAt = in.ReceivedAt.Add(-time.Hour)
		}},
		{"zero recorder", func(in *payment.NewInput) { in.RecordedByMembership = "" }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			in := base
			c.mod(&in)
			if _, err := payment.New(in); !errors.Is(err, payment.ErrInvalid) {
				t.Errorf("want ErrInvalid, got %v", err)
			}
		})
	}
}

func TestFakeRepository_DedupOnExternalReference(t *testing.T) {
	t.Parallel()
	repo := paymenttest.NewFakeRepository()

	in := sampleNewInput(t)
	first, _ := payment.New(in)
	if err := repo.Add(t.Context(), first); err != nil {
		t.Fatalf("first Add: %v", err)
	}

	// Same ExternalReference + tenant → reject.
	in2 := in
	in2.ID = payment.ID(ids.NewV7().String())
	second, _ := payment.New(in2)
	if err := repo.Add(t.Context(), second); !errors.Is(err, payment.ErrAlreadyExistsForExternalReference) {
		t.Errorf("dup external ref: got %v want ErrAlreadyExistsForExternalReference", err)
	}

	// Empty ExternalReference → no dedup (manual entry, operator-trusted).
	in3 := in
	in3.ID = payment.ID(ids.NewV7().String())
	in3.ExternalReference = ""
	third, _ := payment.New(in3)
	if err := repo.Add(t.Context(), third); err != nil {
		t.Errorf("empty-ref Add: %v (should not dedup)", err)
	}

	// Another empty-ref one → still allowed.
	in4 := in3
	in4.ID = payment.ID(ids.NewV7().String())
	fourth, _ := payment.New(in4)
	if err := repo.Add(t.Context(), fourth); err != nil {
		t.Errorf("second empty-ref Add: %v", err)
	}
}

func TestFakeRepository_ListByOrder(t *testing.T) {
	t.Parallel()
	repo := paymenttest.NewFakeRepository()
	tID := tenant.ID(ids.NewV7().String())
	orderID := order.ID(ids.NewV7().String())

	for i, kind := range []payment.Kind{payment.KindFull, payment.KindRefund} {
		in := sampleNewInput(t)
		in.TenantID = tID
		in.OrderID = orderID
		in.ID = payment.ID(ids.NewV7().String())
		in.Kind = kind
		in.ExternalReference = fmtRef(i)
		in.ReceivedAt = fixedNow().Add(time.Duration(i) * time.Hour)
		in.RecordedAt = in.ReceivedAt.Add(time.Minute)
		p, _ := payment.New(in)
		if err := repo.Add(t.Context(), p); err != nil {
			t.Fatalf("Add %d: %v", i, err)
		}
	}

	list, err := repo.ListByOrder(t.Context(), tID, orderID)
	if err != nil {
		t.Fatalf("ListByOrder: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("len=%d want 2", len(list))
	}
	if list[0].Kind() != payment.KindFull {
		t.Errorf("first kind=%s want full", list[0].Kind())
	}
	if list[1].Kind() != payment.KindRefund {
		t.Errorf("second kind=%s want refund", list[1].Kind())
	}
}

func fmtRef(i int) string {
	return "REF-" + string(rune('A'+i))
}

// I6: DB limits (CHECK length(): characters) are refused before the insert.
func TestPayment_New_TextLimits(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		edit func(*payment.NewInput)
		code string
	}{
		{"reference 100 chars ok", func(in *payment.NewInput) { in.ExternalReference = strings.Repeat("x", 100) }, ""},
		{"reference 100 multibyte chars ok", func(in *payment.NewInput) { in.ExternalReference = strings.Repeat("é", 100) }, ""},
		{"reference 101 chars", func(in *payment.NewInput) { in.ExternalReference = strings.Repeat("x", 101) }, "external_reference_too_long"},
		{"notes 2000 chars ok", func(in *payment.NewInput) { in.Notes = strings.Repeat("x", 2000) }, ""},
		{"notes 2001 chars", func(in *payment.NewInput) { in.Notes = strings.Repeat("x", 2001) }, "notes_too_long"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := sampleNewInput(t)
			tc.edit(&in)
			_, err := payment.New(in)
			if tc.code == "" {
				if err != nil {
					t.Fatalf("want ok, got %v", err)
				}
				return
			}
			te, ok := textlimit.Of(err)
			if !errors.Is(err, payment.ErrInvalid) || !ok || te.Code() != tc.code {
				t.Fatalf("want ErrInvalid + %s, got %v", tc.code, err)
			}
		})
	}
}

// A transfer out moves an order's money on account (ruling Q3): NewTransferOut is the only way to build it, and
// it counts negative.
func TestPayment_NewTransferOut(t *testing.T) {
	t.Parallel()
	in := sampleNewInput(t)
	in.Kind, in.Method = payment.KindTransferOut, payment.MethodOrderTransfer
	if _, err := payment.New(in); !errors.Is(err, payment.ErrInvalid) {
		t.Fatalf("New builds no transfer_out: err = %v", err)
	}
	in = sampleNewInput(t)
	in.Method = payment.MethodOrderTransfer
	if _, err := payment.New(in); !errors.Is(err, payment.ErrInvalid) {
		t.Fatalf("New takes no order_transfer method: err = %v", err)
	}

	in = sampleNewInput(t)
	p, err := payment.NewTransferOut(in)
	if err != nil {
		t.Fatalf("NewTransferOut: %v", err)
	}
	if p.Kind() != payment.KindTransferOut || p.Method() != payment.MethodOrderTransfer || p.ExternalReference() != "" || p.ChequeID() != "" {
		t.Fatalf("shape: %s %s ref %q cheque %q", p.Kind(), p.Method(), p.ExternalReference(), p.ChequeID())
	}
	if !p.Kind().IsValid() || !p.Kind().IsNegative() || !payment.MethodOrderTransfer.IsValid() {
		t.Fatal("kind and method are in the catalogue; the kind counts negative")
	}
	full := sampleNewInput(t)
	full.Kind = payment.KindFull
	f, err := payment.New(full)
	if err != nil {
		t.Fatal(err)
	}
	if got := payment.NetPaise([]*payment.Payment{f, p}); got != 0 {
		t.Fatalf("net = %d, want 0 (50000 received, 50000 moved out)", got)
	}
}

// Money received by hand is a receipt (apply credit plan 2 Task 13): orders.payments keeps only what a cheque's clearance
// writes (full, cheque_return, each with its cheque), the refunds and the cancel settlement's transfer out. A full payment
// or a cheque return without its cheque is refused, and token is no kind at all.
func TestPayment_HandFullAndTokenAreRetired(t *testing.T) {
	t.Parallel()
	for _, kind := range []payment.Kind{payment.KindFull, payment.KindChequeReturn} {
		in := sampleNewInput(t)
		in.Kind, in.Method, in.ChequeID, in.ChequePresentation = kind, payment.MethodUPI, "", 0
		if _, err := payment.New(in); !errors.Is(err, payment.ErrInvalid) {
			t.Errorf("%s by hand: err = %v, want ErrInvalid", kind, err)
		}
	}
	in := sampleNewInput(t)
	in.Kind = "token"
	if _, err := payment.New(in); !errors.Is(err, payment.ErrInvalid) {
		t.Errorf("token: err = %v, want ErrInvalid", err)
	}
	if payment.Kind("token").IsValid() {
		t.Error("token is still a payment kind")
	}
	refund := sampleNewInput(t)
	refund.Kind, refund.Method, refund.ChequeID, refund.ChequePresentation = payment.KindRefund, payment.MethodNEFT, "", 0
	if _, err := payment.New(refund); err != nil {
		t.Errorf("a refund by hand: %v", err)
	}
}
