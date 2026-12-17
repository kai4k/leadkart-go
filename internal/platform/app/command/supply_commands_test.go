package command_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
)

func formWith(t *testing.T, name, mobile string) leadform.Form {
	t.Helper()
	f, err := leadform.New(leadform.Input{
		ContactName: name, MobileE164: mobile, Pincode: "411001", City: "Pune", District: "Pune", State: "Maharashtra",
		BusinessType: leadform.BusinessTypePCD, MedicineSystem: leadform.MedicineSystemAllopathic,
		OrderValue: leadform.OrderValueUpto25000, BuyTimeline: leadform.BuyTimelineWithin15Days,
	})
	if err != nil {
		t.Fatalf("form: %v", err)
	}
	return f
}

func createHandler(contacts *platformtest.FakeUnverifiedContactRepository) (command.CreateUnverifiedContactHandler, *platformtest.FakeMobileRegistry) {
	reg := platformtest.NewFakeMobileRegistry(contacts)
	return command.NewCreateUnverifiedContactHandler(platformtest.NewFakeUnitOfWork(contacts), contacts, reg, nowFunc,
		func() unverifiedcontact.ID { return unverifiedcontact.ID(ids.NewV7().String()) }), reg
}

func TestCreate_RefusesLiveDuplicate(t *testing.T) {
	t.Parallel()
	agent := unverifiedcontact.MembershipID(ids.NewV7().String())

	t.Run("a contact still in the queue", func(t *testing.T) {
		t.Parallel()
		contacts := platformtest.NewFakeUnverifiedContactRepository()
		h, _ := createHandler(contacts)
		first, err := h.Handle(t.Context(), command.CreateUnverifiedContactCommand{Form: formWith(t, "One", "+919800000001"), CreatedBy: agent})
		if err != nil {
			t.Fatal(err)
		}
		_, err = h.Handle(t.Context(), command.CreateUnverifiedContactCommand{Form: formWith(t, "Two", "+919800000001"), CreatedBy: agent})
		var dup *unverifiedcontact.DuplicateError
		if !errors.Is(err, unverifiedcontact.ErrDuplicate) || !errors.As(err, &dup) {
			t.Fatalf("second create = %v, want a duplicate", err)
		}
		if dup.Holder.Kind != unverifiedcontact.HolderContact || dup.Holder.ID != first.ContactID.String() {
			t.Errorf("holder = %+v, want the first contact", dup.Holder)
		}
		if len(contacts.Store) != 1 {
			t.Errorf("contacts = %d, want only the first stored", len(contacts.Store))
		}
	})
	t.Run("a lead", func(t *testing.T) {
		t.Parallel()
		contacts := platformtest.NewFakeUnverifiedContactRepository()
		h, reg := createHandler(contacts)
		leadID := platformlead.ID(ids.NewV7().String()).String()
		reg.Leads["+919800000002"] = unverifiedcontact.Holder{Kind: unverifiedcontact.HolderLead, ID: leadID, State: "listed", At: nowFunc()}
		_, err := h.Handle(t.Context(), command.CreateUnverifiedContactCommand{Form: formWith(t, "One", "+919800000002"), CreatedBy: agent})
		var dup *unverifiedcontact.DuplicateError
		if !errors.As(err, &dup) || dup.Holder.Kind != unverifiedcontact.HolderLead || dup.Holder.ID != leadID {
			t.Fatalf("create = %v, want a duplicate held by the lead", err)
		}
	})
}

func TestCreate_WarnsPreviouslyRejected(t *testing.T) {
	t.Parallel()
	contacts := platformtest.NewFakeUnverifiedContactRepository()
	agent := unverifiedcontact.MembershipID(ids.NewV7().String())
	rejectedID := unverifiedcontact.ID(ids.NewV7().String())
	old, err := unverifiedcontact.New(rejectedID, formWith(t, "Old", "+919800000003"), agent, nowFunc())
	if err != nil {
		t.Fatal(err)
	}
	if err := old.StartCall(nowFunc()); err != nil {
		t.Fatal(err)
	}
	if err := old.MarkRejected("wrong number", agent, nowFunc()); err != nil {
		t.Fatal(err)
	}
	if err := contacts.Add(t.Context(), old); err != nil {
		t.Fatal(err)
	}
	h, _ := createHandler(contacts)
	out, err := h.Handle(t.Context(), command.CreateUnverifiedContactCommand{Form: formWith(t, "New", "+919800000003"), CreatedBy: agent})
	if err != nil {
		t.Fatalf("create after a rejected one = %v, want it allowed", err)
	}
	if !out.PreviouslyRejected {
		t.Error("PreviouslyRejected = false, want the warning")
	}
	if len(contacts.Store) != 2 {
		t.Errorf("contacts = %d, want both", len(contacts.Store))
	}
}

func TestEdit_ClaimsAChangedMobileOnly(t *testing.T) {
	t.Parallel()
	contacts := platformtest.NewFakeUnverifiedContactRepository()
	agent := unverifiedcontact.MembershipID(ids.NewV7().String())
	create, reg := createHandler(contacts)
	a, err := create.Handle(t.Context(), command.CreateUnverifiedContactCommand{Form: formWith(t, "A", "+919800000011"), CreatedBy: agent})
	if err != nil {
		t.Fatal(err)
	}
	b, err := create.Handle(t.Context(), command.CreateUnverifiedContactCommand{Form: formWith(t, "B", "+919800000012"), CreatedBy: agent})
	if err != nil {
		t.Fatal(err)
	}
	edit := command.NewEditUnverifiedContactHandler(platformtest.NewFakeUnitOfWork(contacts), contacts, reg, nowFunc)
	reg.Claimed = nil

	if err := edit.Handle(t.Context(), command.EditUnverifiedContactCommand{ContactID: a.ContactID, Form: formWith(t, "A renamed", "+919800000011"), EditedBy: agent}); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if len(reg.Claimed) != 0 {
		t.Errorf("claims = %v, want none for an unchanged mobile", reg.Claimed)
	}
	err = edit.Handle(t.Context(), command.EditUnverifiedContactCommand{ContactID: a.ContactID, Form: formWith(t, "A", "+919800000012"), EditedBy: agent})
	var dup *unverifiedcontact.DuplicateError
	if !errors.As(err, &dup) || dup.Holder.ID != b.ContactID.String() {
		t.Fatalf("edit onto B's mobile = %v, want a duplicate held by B", err)
	}
	if got, _ := contacts.GetByID(t.Context(), a.ContactID); got.Form().MobileE164() != "+919800000011" {
		t.Errorf("mobile = %s, want it unchanged after the refusal", got.Form().MobileE164())
	}
	if err := edit.Handle(t.Context(), command.EditUnverifiedContactCommand{ContactID: a.ContactID, Form: formWith(t, "A", "+919800000013"), EditedBy: agent}); err != nil {
		t.Errorf("edit onto a free mobile: %v", err)
	}
	if err := edit.Handle(t.Context(), command.EditUnverifiedContactCommand{ContactID: unverifiedcontact.ID(ids.NewV7().String()), Form: formWith(t, "X", "+919800000014"), EditedBy: agent}); !errors.Is(err, command.ErrContactNotFound) {
		t.Errorf("edit of an unknown contact = %v, want ErrContactNotFound", err)
	}
}

func TestSetDoNotContact_SetsLiftsAndRefusesBlank(t *testing.T) {
	t.Parallel()
	contacts := platformtest.NewFakeUnverifiedContactRepository()
	agent := unverifiedcontact.MembershipID(ids.NewV7().String())
	id, _ := seedNewContact(t, contacts)
	h := command.NewSetDoNotContactHandler(contacts, nowFunc)

	if err := h.Handle(t.Context(), command.SetDoNotContactCommand{ContactID: id, On: true, Reason: "asked us to stop", By: agent}); err != nil {
		t.Fatal(err)
	}
	if c, _ := contacts.GetByID(t.Context(), id); !c.DoNotContact().On {
		t.Error("mark = off, want on")
	}
	before := len(contacts.DrainedEvents)
	if err := h.Handle(t.Context(), command.SetDoNotContactCommand{ContactID: id, On: true, Reason: "again", By: agent}); err != nil {
		t.Fatal(err)
	}
	if len(contacts.DrainedEvents) != before {
		t.Error("setting the mark again recorded an event, want none")
	}
	if err := h.Handle(t.Context(), command.SetDoNotContactCommand{ContactID: id, On: false, Reason: "they called back", By: agent}); err != nil {
		t.Fatal(err)
	}
	if c, _ := contacts.GetByID(t.Context(), id); c.DoNotContact().On {
		t.Error("mark = on, want lifted")
	}
	if err := h.Handle(t.Context(), command.SetDoNotContactCommand{ContactID: id, On: true, Reason: " ", By: agent}); !errors.Is(err, unverifiedcontact.ErrInvalid) {
		t.Errorf("blank reason = %v, want ErrInvalid", err)
	}
	if err := h.Handle(t.Context(), command.SetDoNotContactCommand{ContactID: unverifiedcontact.ID(ids.NewV7().String()), On: true, Reason: "x", By: agent}); !errors.Is(err, command.ErrContactNotFound) {
		t.Errorf("unknown contact = %v, want ErrContactNotFound", err)
	}
}
