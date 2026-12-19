package command_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
)

// TestRejectUnverifiedContact_HappyPath: contact transitions to
// Rejected; the mapper writes the outbox row. C2 — review-pass.
func TestRejectUnverifiedContact_HappyPath(t *testing.T) {
	t.Parallel()

	contacts := platformtest.NewFakeUnverifiedContactRepository()

	// Seed: a fresh New-state contact.
	agentID := unverifiedcontact.MembershipID(ids.NewV7().String())
	cID := unverifiedcontact.ID(ids.NewV7().String())
	c, err := unverifiedcontact.New(cID, sampleForm(t), agentID, nowFunc())
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := contacts.Add(t.Context(), c); err != nil {
		t.Fatalf("seed add: %v", err)
	}

	h := command.NewRejectUnverifiedContactHandler(contacts, nowFunc)
	err = h.Handle(t.Context(), command.RejectUnverifiedContactCommand{
		ContactID:  cID,
		ReasonCode: unverifiedcontact.ReasonOther,
		Reason:     "Obvious test data",
		RejectedBy: agentID,
	})
	if err != nil {
		t.Fatalf("handle: %v", err)
	}

	loaded, _ := contacts.GetByID(t.Context(), cID)
	if loaded.State() != unverifiedcontact.StateRejected {
		t.Errorf("state=%q want rejected", loaded.State())
	}
	if loaded.RejectionReason() != "Obvious test data" {
		t.Errorf("reason=%q", loaded.RejectionReason())
	}
}

// TestRejectUnverifiedContact_ContactNotFound: missing contact surfaces
// the typed sentinel HTTP maps to 404. C2.
func TestRejectUnverifiedContact_ContactNotFound(t *testing.T) {
	t.Parallel()

	contacts := platformtest.NewFakeUnverifiedContactRepository()
	h := command.NewRejectUnverifiedContactHandler(contacts, nowFunc)

	err := h.Handle(t.Context(), command.RejectUnverifiedContactCommand{
		ContactID:  unverifiedcontact.ID("01900000-0000-7000-8000-000000000999"),
		ReasonCode: unverifiedcontact.ReasonOther,
		Reason:     "anything",
		RejectedBy: unverifiedcontact.MembershipID(ids.NewV7().String()),
	})
	if !errors.Is(err, command.ErrContactNotFound) {
		t.Fatalf("expected ErrContactNotFound, got %v", err)
	}
}

// TestRejectUnverifiedContact_FromInCallState: an already-InCall
// contact skips the StartCall promotion and goes straight to
// MarkRejected. C2.
func TestRejectUnverifiedContact_FromInCallState(t *testing.T) {
	t.Parallel()

	contacts := platformtest.NewFakeUnverifiedContactRepository()

	agentID := unverifiedcontact.MembershipID(ids.NewV7().String())
	cID := unverifiedcontact.ID(ids.NewV7().String())
	c, err := unverifiedcontact.New(cID, sampleForm(t), agentID, nowFunc())
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := c.StartCall(nowFunc()); err != nil {
		t.Fatalf("seed start call: %v", err)
	}
	if err := contacts.Add(t.Context(), c); err != nil {
		t.Fatalf("seed add: %v", err)
	}

	h := command.NewRejectUnverifiedContactHandler(contacts, nowFunc)
	err = h.Handle(t.Context(), command.RejectUnverifiedContactCommand{
		ContactID:  cID,
		ReasonCode: unverifiedcontact.ReasonOther,
		Reason:     "Customer not interested",
		RejectedBy: agentID,
	})
	if err != nil {
		t.Fatalf("handle: %v", err)
	}
	loaded, _ := contacts.GetByID(t.Context(), cID)
	if loaded.State() != unverifiedcontact.StateRejected {
		t.Errorf("state=%q want rejected", loaded.State())
	}
}

// A contact marked do-not-contact while still new can be rejected: a rejection never contacts the person, so the mark does not
// block it, and the mark stays on the contact.
func TestRejectUnverifiedContact_ANewContactMarkedDoNotContact(t *testing.T) {
	t.Parallel()

	contacts := platformtest.NewFakeUnverifiedContactRepository()
	agentID := unverifiedcontact.MembershipID(ids.NewV7().String())
	cID := unverifiedcontact.ID(ids.NewV7().String())
	c, err := unverifiedcontact.New(cID, sampleForm(t), agentID, nowFunc())
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := contacts.Add(t.Context(), c); err != nil {
		t.Fatalf("seed add: %v", err)
	}
	markNumber(t, contacts, cID, agentID)

	h := command.NewRejectUnverifiedContactHandler(contacts, nowFunc)
	if err := h.Handle(t.Context(), command.RejectUnverifiedContactCommand{ContactID: cID, ReasonCode: unverifiedcontact.ReasonWrongNumber, Reason: "wrong number", RejectedBy: agentID}); err != nil {
		t.Fatalf("handle = %v, want the marked contact rejected", err)
	}
	loaded, _ := contacts.GetByID(t.Context(), cID)
	if loaded.State() != unverifiedcontact.StateRejected || !loaded.DoNotContact().On {
		t.Errorf("state = %q, mark on = %v; want rejected with the mark kept", loaded.State(), loaded.DoNotContact().On)
	}
}

// A rejection names its reason from the closed set; one outside it is refused and the contact stays open.
func TestReject_ReasonCodeClosedSet(t *testing.T) {
	t.Parallel()
	for _, code := range unverifiedcontact.ReasonCodes() {
		contacts := platformtest.NewFakeUnverifiedContactRepository()
		cID, agentID := seedNewContact(t, contacts)
		h := command.NewRejectUnverifiedContactHandler(contacts, nowFunc)
		if err := h.Handle(t.Context(), command.RejectUnverifiedContactCommand{ContactID: cID, ReasonCode: code, Reason: "typed words", RejectedBy: agentID}); err != nil {
			t.Fatalf("code %q: %v", code, err)
		}
		if c, _ := contacts.GetByID(t.Context(), cID); c.RejectionReasonCode() != code {
			t.Errorf("stored code %q, want %q", c.RejectionReasonCode(), code)
		}
	}
	contacts := platformtest.NewFakeUnverifiedContactRepository()
	cID, agentID := seedNewContact(t, contacts)
	h := command.NewRejectUnverifiedContactHandler(contacts, nowFunc)
	err := h.Handle(t.Context(), command.RejectUnverifiedContactCommand{ContactID: cID, ReasonCode: "made_up", Reason: "x", RejectedBy: agentID})
	if !errors.Is(err, unverifiedcontact.ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
	if c, _ := contacts.GetByID(t.Context(), cID); c.State() != unverifiedcontact.StateNew {
		t.Errorf("a refused reject left the contact %q", c.State())
	}
}
