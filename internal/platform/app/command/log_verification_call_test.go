package command_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/verificationcall"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
)

// seedNewContact inserts a fresh New-state contact.
func seedNewContact(t *testing.T, contacts *platformtest.FakeUnverifiedContactRepository) (unverifiedcontact.ID, unverifiedcontact.MembershipID) {
	t.Helper()
	agentID := unverifiedcontact.MembershipID(ids.NewV7().String())
	cID := unverifiedcontact.ID(ids.NewV7().String())
	c, err := unverifiedcontact.New(cID, sampleForm(t), agentID, nowFunc())
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := contacts.Add(t.Context(), c); err != nil {
		t.Fatalf("seed add: %v", err)
	}
	return cID, agentID
}

func TestLogVerificationCall_NoAnswerLeavesContactInCall(t *testing.T) {
	t.Parallel()

	contacts := platformtest.NewFakeUnverifiedContactRepository()
	calls := platformtest.NewFakeVerificationCallRepository()
	uow := platformtest.NewFakeUnitOfWork()

	cID, agentID := seedNewContact(t, contacts)

	h := command.NewLogVerificationCallHandler(uow, calls, contacts, nowFunc, func() verificationcall.ID { return verificationcall.ID(ids.NewV7().String()) })
	out, err := h.Handle(t.Context(), command.LogVerificationCallCommand{
		ContactID: cID,
		Outcome:   verificationcall.OutcomeNoAnswer,
		Notes:     "Rang out",
		LoggedBy:  agentID,
	})
	if err != nil {
		t.Fatalf("handle: %v", err)
	}
	if out.CallID == "" {
		t.Error("expected CallID")
	}
	// Handler's StartCall promoted the contact to InCall.
	loaded, _ := contacts.GetByID(t.Context(), cID)
	if loaded.State() != unverifiedcontact.StateInCall {
		t.Errorf("state=%q want in_call", loaded.State())
	}
}

func TestLogVerificationCall_BusyMarksContactBusyWithWindow(t *testing.T) {
	t.Parallel()

	contacts := platformtest.NewFakeUnverifiedContactRepository()
	calls := platformtest.NewFakeVerificationCallRepository()
	uow := platformtest.NewFakeUnitOfWork()

	cID, agentID := seedNewContact(t, contacts)

	cbStart := nowFunc().Add(time.Hour)
	cbEnd := cbStart.Add(30 * time.Minute)

	h := command.NewLogVerificationCallHandler(uow, calls, contacts, nowFunc, func() verificationcall.ID { return verificationcall.ID(ids.NewV7().String()) })
	_, err := h.Handle(t.Context(), command.LogVerificationCallCommand{
		ContactID:             cID,
		Outcome:               verificationcall.OutcomeBusy,
		Notes:                 "Customer asked to call later",
		CallbackWindowStartAt: cbStart,
		CallbackWindowEndAt:   cbEnd,
		LoggedBy:              agentID,
	})
	if err != nil {
		t.Fatalf("handle: %v", err)
	}
	loaded, _ := contacts.GetByID(t.Context(), cID)
	if loaded.State() != unverifiedcontact.StateBusy {
		t.Errorf("state=%q want busy", loaded.State())
	}
	if !loaded.BusyCallbackAt().Equal(cbStart) {
		t.Errorf("BusyCallbackAt mismatch")
	}
}

func TestLogVerificationCall_ContactNotFound(t *testing.T) {
	t.Parallel()

	contacts := platformtest.NewFakeUnverifiedContactRepository()
	calls := platformtest.NewFakeVerificationCallRepository()
	uow := platformtest.NewFakeUnitOfWork()

	h := command.NewLogVerificationCallHandler(uow, calls, contacts, nowFunc, func() verificationcall.ID { return verificationcall.ID(ids.NewV7().String()) })
	_, err := h.Handle(t.Context(), command.LogVerificationCallCommand{
		ContactID: unverifiedcontact.ID("01900000-0000-7000-8000-000000000999"),
		Outcome:   verificationcall.OutcomeNoAnswer,
		LoggedBy:  unverifiedcontact.MembershipID(ids.NewV7().String()),
	})
	if !errors.Is(err, command.ErrContactNotFound) {
		t.Errorf("expected ErrContactNotFound, got %v", err)
	}
}

// A call is a contact: no call is logged on a contact marked do-not-contact, whatever state it is in.
func TestLogVerificationCall_RefusedWhileMarkedInEveryState(t *testing.T) {
	t.Parallel()

	for name, move := range map[string]func(*unverifiedcontact.UnverifiedContact, unverifiedcontact.MembershipID) error{
		"new": func(*unverifiedcontact.UnverifiedContact, unverifiedcontact.MembershipID) error { return nil },
		"in_call": func(c *unverifiedcontact.UnverifiedContact, _ unverifiedcontact.MembershipID) error {
			return c.StartCall(nowFunc())
		},
		"rejected": func(c *unverifiedcontact.UnverifiedContact, by unverifiedcontact.MembershipID) error {
			return c.MarkRejected(unverifiedcontact.ReasonOther, "wrong number", by, nowFunc())
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			contacts := platformtest.NewFakeUnverifiedContactRepository()
			calls := platformtest.NewFakeVerificationCallRepository()
			agentID := unverifiedcontact.MembershipID(ids.NewV7().String())
			cID := unverifiedcontact.ID(ids.NewV7().String())
			c, err := unverifiedcontact.New(cID, sampleForm(t), agentID, nowFunc())
			if err != nil {
				t.Fatalf("seed: %v", err)
			}
			if err := move(c, agentID); err != nil {
				t.Fatalf("move: %v", err)
			}
			if err := contacts.Add(t.Context(), c); err != nil {
				t.Fatalf("seed add: %v", err)
			}
			markNumber(t, contacts, cID, agentID)
			h := command.NewLogVerificationCallHandler(platformtest.NewFakeUnitOfWork(), calls, contacts, nowFunc, func() verificationcall.ID { return verificationcall.ID(ids.NewV7().String()) })
			_, err = h.Handle(t.Context(), command.LogVerificationCallCommand{ContactID: cID, Outcome: verificationcall.OutcomeNoAnswer, LoggedBy: agentID})
			if !errors.Is(err, unverifiedcontact.ErrDoNotContact) {
				t.Errorf("a call on a marked %s contact = %v, want ErrDoNotContact", name, err)
			}
		})
	}
}

// A call may carry the answer to the one consent question; one that did not ask keeps none.
func TestLogCall_RecordsConsentAnswer(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	for name, tc := range map[string]struct {
		given *bool
		want  *bool
	}{"not asked": {nil, nil}, "agreed": {&yes, &yes}, "declined": {&no, &no}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			contacts := platformtest.NewFakeUnverifiedContactRepository()
			calls := platformtest.NewFakeVerificationCallRepository()
			cID, agentID := seedNewContact(t, contacts)
			h := command.NewLogVerificationCallHandler(platformtest.NewFakeUnitOfWork(contacts), calls, contacts, nowFunc,
				func() verificationcall.ID { return verificationcall.ID(ids.NewV7().String()) })
			out, err := h.Handle(t.Context(), command.LogVerificationCallCommand{ContactID: cID, Outcome: verificationcall.OutcomeNoAnswer, LoggedBy: agentID, ConsentGiven: tc.given})
			if err != nil {
				t.Fatalf("handle: %v", err)
			}
			got := calls.Store[0]
			if got.ID() != out.CallID {
				t.Fatalf("stored call %s, want %s", got.ID(), out.CallID)
			}
			if (got.ConsentGiven() == nil) != (tc.want == nil) || (tc.want != nil && *got.ConsentGiven() != *tc.want) {
				t.Errorf("consent = %v, want %v", got.ConsentGiven(), tc.want)
			}
		})
	}
}
