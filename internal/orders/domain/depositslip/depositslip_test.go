package depositslip_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/orders/domain/depositslip"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
)

var now = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func newSlip(t *testing.T) *depositslip.Slip {
	t.Helper()
	s, err := depositslip.NewSlip(depositslip.NewInput{ID: "s1", TenantID: "t1", NumberSeq: 7, BankAccountID: "b1", BankLabel: "HDFC current", CreatedBy: "m1", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestNewSlip_RequiresItsFacts(t *testing.T) {
	t.Parallel()
	for name, in := range map[string]depositslip.NewInput{
		"no id":     {TenantID: "t1", NumberSeq: 1, BankAccountID: "b", BankLabel: "x", CreatedBy: "m", Now: now},
		"no number": {ID: "s", TenantID: "t1", BankAccountID: "b", BankLabel: "x", CreatedBy: "m", Now: now},
		"no label":  {ID: "s", TenantID: "t1", NumberSeq: 1, BankAccountID: "b", CreatedBy: "m", Now: now},
		"no bank":   {ID: "s", TenantID: "t1", NumberSeq: 1, BankLabel: "x", CreatedBy: "m", Now: now},
		"no author": {ID: "s", TenantID: "t1", NumberSeq: 1, BankAccountID: "b", BankLabel: "x", Now: now},
		"no time":   {ID: "s", TenantID: "t1", NumberSeq: 1, BankAccountID: "b", BankLabel: "x", CreatedBy: "m"},
	} {
		if _, err := depositslip.NewSlip(in); !errors.Is(err, depositslip.ErrInvalid) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

var printed = depositslip.Printed{Seller: invoice.Seller{LegalName: "Seller Pharma"}, Account: invoice.Bank{AccountNumber: "1"}}

func TestSlip_DraftThenDeposited(t *testing.T) {
	t.Parallel()
	s := newSlip(t)
	if s.State() != depositslip.StateDraft || s.TotalPaise() != 0 {
		t.Fatalf("new slip: %s %d", s.State(), s.TotalPaise())
	}
	if err := s.Deposit(now, printed, now); !errors.Is(err, depositslip.ErrInvalid) {
		t.Fatalf("an empty slip cannot be deposited: %v", err)
	}
	for name, lines := range map[string][]depositslip.Line{
		"none":      nil,
		"no id":     {{AmountPaise: 100}},
		"no amount": {{ChequeID: "c1"}},
	} {
		if err := s.ReplaceCheques(lines, now); !errors.Is(err, depositslip.ErrInvalid) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if err := s.ReplaceCheques([]depositslip.Line{{ChequeID: "c1", AmountPaise: 100}, {ChequeID: "c1", AmountPaise: 50}}, now); !errors.Is(err, depositslip.ErrInvalid) {
		t.Fatalf("a cheque twice: %v", err)
	}
	if err := s.ReplaceCheques([]depositslip.Line{{ChequeID: "c1", AmountPaise: 100}, {ChequeID: "c2", AmountPaise: 50}}, now); err != nil {
		t.Fatal(err)
	}
	if s.TotalPaise() != 150 {
		t.Fatalf("total = %d", s.TotalPaise())
	}
	day := now.AddDate(0, 0, 1)
	for name, missing := range map[string]depositslip.Printed{"no company": {Account: printed.Account}, "no account": {Seller: printed.Seller}} {
		if err := s.Deposit(day, missing, now); !errors.Is(err, depositslip.ErrInvalid) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if err := s.Deposit(day, printed, now); err != nil {
		t.Fatal(err)
	}
	if s.State() != depositslip.StateDeposited || s.DepositOn() == nil || !s.DepositOn().Equal(day) {
		t.Fatalf("deposited slip: %s %v", s.State(), s.DepositOn())
	}
	if err := s.Deposit(day, printed, now); !errors.Is(err, depositslip.ErrNotDraft) {
		t.Fatalf("a second deposit: %v", err)
	}
	if err := s.ReplaceCheques(nil, now); !errors.Is(err, depositslip.ErrNotDraft) {
		t.Fatalf("a deposited slip is closed: %v", err)
	}
}
