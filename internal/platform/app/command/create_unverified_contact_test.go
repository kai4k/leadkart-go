package command_test

import (
	"context"
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/verificationcall"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
	"testing"
)

// failingContactRepo's Add always errors — to assert the handler wraps
// (rather than swallows) a repository failure. Add is the only method the
// happy path touches; the others panic if hit.
type failingContactRepo struct{ err error }

func (r failingContactRepo) Add(context.Context, *unverifiedcontact.UnverifiedContact) error {
	return r.err
}

func (failingContactRepo) UpdateByID(context.Context, unverifiedcontact.ID, func(*unverifiedcontact.UnverifiedContact) (bool, error)) error {
	panic("not used")
}

func (failingContactRepo) GetByID(context.Context, unverifiedcontact.ID) (*unverifiedcontact.UnverifiedContact, error) {
	panic("not used")
}

// TestCreateUnverifiedContact_PersistsAndDrainsCreatedEvent: contact
// lands in the repo and the CreatedEvent drains off the aggregate (the
// outbox writer maps it to UnverifiedContactCreatedV1 — adapter tests).
// C2 — review-pass.
func TestCreateUnverifiedContact_PersistsAndDrainsCreatedEvent(t *testing.T) {
	t.Parallel()

	contacts := platformtest.NewFakeUnverifiedContactRepository()
	h := command.NewCreateUnverifiedContactHandler(platformtest.NewFakeUnitOfWork(), contacts, platformtest.NewFakeMobileRegistry(contacts), nowFunc, func() unverifiedcontact.ID { return unverifiedcontact.ID(ids.NewV7().String()) })

	agentID := unverifiedcontact.MembershipID(ids.NewV7().String())
	out, err := h.Handle(t.Context(), command.CreateUnverifiedContactCommand{
		Form:      sampleForm(t),
		CreatedBy: agentID,
	})
	if err != nil {
		t.Fatalf("handle: %v", err)
	}
	if out.ContactID == "" {
		t.Fatal("expected non-empty ContactID")
	}

	// Aggregate landed in the fake.
	got, err := contacts.GetByID(t.Context(), out.ContactID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got.State() != unverifiedcontact.StateNew {
		t.Errorf("state=%q want new", got.State())
	}
	if got.CreatedByMembershipID() != agentID {
		t.Errorf("CreatedByMembershipID=%q want %q", got.CreatedByMembershipID(), agentID)
	}
	if got.Form().MobileE164() != "+919876543210" {
		t.Errorf("form not round-tripped: %q", got.Form().MobileE164())
	}

	// Add drains the CreatedEvent; the mapper turns it into
	// UnverifiedContactCreatedV1 (integrationevents arch tests).
	if len(contacts.DrainedEvents) != 1 {
		t.Fatalf("expected 1 drained event, got %d", len(contacts.DrainedEvents))
	}
	if _, ok := contacts.DrainedEvents[0].(unverifiedcontact.CreatedEvent); !ok {
		t.Errorf("expected CreatedEvent, got %T", contacts.DrainedEvents[0])
	}
}

// TestCreateUnverifiedContact_RepositoryErrorBubbles: the handler must wrap,
// not swallow, a repository failure.
func TestCreateUnverifiedContact_RepositoryErrorBubbles(t *testing.T) {
	t.Parallel()

	wantErr := errors.New("db down")
	h := command.NewCreateUnverifiedContactHandler(platformtest.NewFakeUnitOfWork(), failingContactRepo{err: wantErr}, platformtest.NewFakeMobileRegistry(platformtest.NewFakeUnverifiedContactRepository()), nowFunc, func() unverifiedcontact.ID { return unverifiedcontact.ID(ids.NewV7().String()) })

	_, err := h.Handle(t.Context(), command.CreateUnverifiedContactCommand{
		Form:      sampleForm(t),
		CreatedBy: unverifiedcontact.MembershipID(ids.NewV7().String()),
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want wrapped %v", err, wantErr)
	}
}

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
	if err := old.MarkRejected(unverifiedcontact.ReasonWrongNumber, "wrong number", agent, nowFunc()); err != nil {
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
	h := setHandler(contacts)

	if err := h.Handle(t.Context(), command.SetDoNotContactCommand{ContactID: id, On: true, Reason: "asked us to stop", By: agent}); err != nil {
		t.Fatal(err)
	}
	if c, _ := contacts.GetByID(t.Context(), id); !c.DoNotContact().On {
		t.Error("mark = off, want on")
	}
	before := len(contacts.Numbers.DrainedEvents)
	if err := h.Handle(t.Context(), command.SetDoNotContactCommand{ContactID: id, On: true, Reason: "again", By: agent}); err != nil {
		t.Fatal(err)
	}
	if len(contacts.Numbers.DrainedEvents) != before {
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

// Do-not-contact follows the number: it is the person's request about their phone. Rejecting a marked contact keeps the mark on
// the number, so a create of that number is refused until the mark is lifted on the contact that holds it.
func TestCreate_RefusedWhileAContactOnTheNumberCarriesTheMark(t *testing.T) {
	t.Parallel()
	contacts := platformtest.NewFakeUnverifiedContactRepository()
	agent := unverifiedcontact.MembershipID(ids.NewV7().String())
	create, _ := createHandler(contacts)
	const mobile = "+919800000021"
	first, err := create.Handle(t.Context(), command.CreateUnverifiedContactCommand{Form: formWith(t, "Asked", mobile), CreatedBy: agent})
	if err != nil {
		t.Fatal(err)
	}
	set := setHandler(contacts)
	if err := set.Handle(t.Context(), command.SetDoNotContactCommand{ContactID: first.ContactID, On: true, Reason: "asked us to stop", By: agent}); err != nil {
		t.Fatal(err)
	}
	reject := command.NewRejectUnverifiedContactHandler(contacts, nowFunc)
	if err := reject.Handle(t.Context(), command.RejectUnverifiedContactCommand{ContactID: first.ContactID, ReasonCode: unverifiedcontact.ReasonWrongNumber, Reason: "wrong number", RejectedBy: agent}); err != nil {
		t.Fatal(err)
	}

	_, err = create.Handle(t.Context(), command.CreateUnverifiedContactCommand{Form: formWith(t, "Again", mobile), CreatedBy: agent})
	if !errors.Is(err, unverifiedcontact.ErrDoNotContact) {
		t.Fatalf("create of a marked number = %v, want ErrDoNotContact", err)
	}
	if len(contacts.Store) != 1 {
		t.Errorf("contacts = %d, want only the first: the refused create stored nothing", len(contacts.Store))
	}

	if err := set.Handle(t.Context(), command.SetDoNotContactCommand{ContactID: first.ContactID, On: false, Reason: "they called us", By: agent}); err != nil {
		t.Fatal(err)
	}
	out, err := create.Handle(t.Context(), command.CreateUnverifiedContactCommand{Form: formWith(t, "Again", mobile), CreatedBy: agent})
	if err != nil || !out.PreviouslyRejected {
		t.Fatalf("create after the mark was lifted = %+v, %v; want it allowed with the rejected warning", out, err)
	}
}

func TestEdit_RefusedOntoAMarkedNumberAndOffAMarkedContactsNumber(t *testing.T) {
	t.Parallel()
	contacts := platformtest.NewFakeUnverifiedContactRepository()
	agent := unverifiedcontact.MembershipID(ids.NewV7().String())
	create, reg := createHandler(contacts)
	marked, err := create.Handle(t.Context(), command.CreateUnverifiedContactCommand{Form: formWith(t, "Marked", "+919800000031"), CreatedBy: agent})
	if err != nil {
		t.Fatal(err)
	}
	other, err := create.Handle(t.Context(), command.CreateUnverifiedContactCommand{Form: formWith(t, "Other", "+919800000032"), CreatedBy: agent})
	if err != nil {
		t.Fatal(err)
	}
	set := setHandler(contacts)
	if err := set.Handle(t.Context(), command.SetDoNotContactCommand{ContactID: marked.ContactID, On: true, Reason: "asked us to stop", By: agent}); err != nil {
		t.Fatal(err)
	}
	edit := command.NewEditUnverifiedContactHandler(platformtest.NewFakeUnitOfWork(contacts), contacts, reg, nowFunc)

	if err := edit.Handle(t.Context(), command.EditUnverifiedContactCommand{ContactID: other.ContactID, Form: formWith(t, "Other", "+919800000031"), EditedBy: agent}); !errors.Is(err, unverifiedcontact.ErrDoNotContact) {
		t.Errorf("edit onto a marked number = %v, want ErrDoNotContact", err)
	}
	if err := edit.Handle(t.Context(), command.EditUnverifiedContactCommand{ContactID: marked.ContactID, Form: formWith(t, "Marked", "+919800000039"), EditedBy: agent}); !errors.Is(err, unverifiedcontact.ErrDoNotContact) {
		t.Errorf("changing the mobile of a marked contact = %v, want ErrDoNotContact (the mark belongs to the number)", err)
	}
	if err := edit.Handle(t.Context(), command.EditUnverifiedContactCommand{ContactID: marked.ContactID, Form: formWith(t, "Marked renamed", "+919800000031"), EditedBy: agent}); err != nil {
		t.Errorf("renaming a marked contact = %v, want it allowed", err)
	}
	if got, _ := contacts.GetByID(t.Context(), other.ContactID); got.Form().MobileE164() != "+919800000032" {
		t.Errorf("mobile = %s, want it unchanged after the refusal", got.Form().MobileE164())
	}
}

// lockProbeRepo notes whether an update callback is running (the row is locked then) and counts plain reads.
type lockProbeRepo struct {
	unverifiedcontact.Repository
	inUpdate bool
	reads    int
}

func (r *lockProbeRepo) GetByID(ctx context.Context, id unverifiedcontact.ID) (*unverifiedcontact.UnverifiedContact, error) {
	r.reads++
	return r.Repository.GetByID(ctx, id)
}

func (r *lockProbeRepo) UpdateByID(ctx context.Context, id unverifiedcontact.ID, fn func(*unverifiedcontact.UnverifiedContact) (bool, error)) error {
	return r.Repository.UpdateByID(ctx, id, func(c *unverifiedcontact.UnverifiedContact) (bool, error) {
		r.inUpdate = true
		defer func() { r.inUpdate = false }()
		return fn(c)
	})
}

// lockProbeClaimer records whether each claim ran while the row was locked.
type lockProbeClaimer struct {
	unverifiedcontact.MobileClaimer
	repo   *lockProbeRepo
	locked []bool
}

func (c *lockProbeClaimer) Claim(ctx context.Context, mobile string, except unverifiedcontact.ID) (*unverifiedcontact.Holder, bool, error) {
	c.locked = append(c.locked, c.repo.inUpdate)
	return c.MobileClaimer.Claim(ctx, mobile, except)
}

// The edit compares the mobile on the contact the lock returns and claims the new number inside the locked update, never on a
// plain read made before it: two edits of one contact cannot both compare against the old number.
func TestEdit_ComparesAndClaimsTheMobileInsideTheLockedUpdate(t *testing.T) {
	t.Parallel()
	contacts := platformtest.NewFakeUnverifiedContactRepository()
	agent := unverifiedcontact.MembershipID(ids.NewV7().String())
	create, reg := createHandler(contacts)
	a, err := create.Handle(t.Context(), command.CreateUnverifiedContactCommand{Form: formWith(t, "A", "+919800000041"), CreatedBy: agent})
	if err != nil {
		t.Fatal(err)
	}
	repo := &lockProbeRepo{Repository: contacts}
	claimer := &lockProbeClaimer{MobileClaimer: reg, repo: repo}
	edit := command.NewEditUnverifiedContactHandler(platformtest.NewFakeUnitOfWork(contacts), repo, claimer, nowFunc)

	if err := edit.Handle(t.Context(), command.EditUnverifiedContactCommand{ContactID: a.ContactID, Form: formWith(t, "A", "+919800000042"), EditedBy: agent}); err != nil {
		t.Fatalf("edit: %v", err)
	}
	if repo.reads != 0 {
		t.Errorf("plain reads = %d, want 0: the compare belongs to the locked update", repo.reads)
	}
	if len(claimer.locked) != 1 || !claimer.locked[0] {
		t.Errorf("claims inside the lock = %v, want one, inside", claimer.locked)
	}
}

// setHandler is the mark handler over the fakes: the contacts and the register are one store of marks.
func setHandler(contacts *platformtest.FakeUnverifiedContactRepository) command.SetDoNotContactHandler {
	return command.NewSetDoNotContactHandler(platformtest.NewFakeUnitOfWork(contacts), contacts, platformtest.NewFakeDoNotContactRepository(contacts), nowFunc)
}

// markNumber marks the number of a stored contact as staff do, through the register.
func markNumber(t *testing.T, contacts *platformtest.FakeUnverifiedContactRepository, id unverifiedcontact.ID, by unverifiedcontact.MembershipID) {
	t.Helper()
	if err := setHandler(contacts).Handle(t.Context(), command.SetDoNotContactCommand{ContactID: id, On: true, Reason: "asked us to stop", By: by}); err != nil {
		t.Fatalf("mark: %v", err)
	}
}

// The mark belongs to the number, not to the record staff marked it through. The review's sequence: X is created and rejected, Y
// is created on the same number (a warning, not a refusal), staff mark X; a call on Y is refused (Y obeys the mark though it
// was never marked itself), and so are its verification and its callback. Lifting the mark through X lets Y be called again.
func TestSetDoNotContact_MarksTheNumberSoALiveTwinObeysIt(t *testing.T) {
	t.Parallel()
	contacts := platformtest.NewFakeUnverifiedContactRepository()
	agent := unverifiedcontact.MembershipID(ids.NewV7().String())
	create, _ := createHandler(contacts)
	const mobile = "+919800000071"
	x, err := create.Handle(t.Context(), command.CreateUnverifiedContactCommand{Form: formWith(t, "X", mobile), CreatedBy: agent})
	if err != nil {
		t.Fatal(err)
	}
	if err := command.NewRejectUnverifiedContactHandler(contacts, nowFunc).Handle(t.Context(), command.RejectUnverifiedContactCommand{ContactID: x.ContactID, ReasonCode: unverifiedcontact.ReasonWrongNumber, Reason: "wrong", RejectedBy: agent}); err != nil {
		t.Fatal(err)
	}
	y, err := create.Handle(t.Context(), command.CreateUnverifiedContactCommand{Form: formWith(t, "Y", mobile), CreatedBy: agent})
	if err != nil || !y.PreviouslyRejected {
		t.Fatalf("create Y = %+v, %v; want it allowed with the rejected warning", y, err)
	}
	markNumber(t, contacts, x.ContactID, agent)

	calls := platformtest.NewFakeVerificationCallRepository()
	logCall := command.NewLogVerificationCallHandler(platformtest.NewFakeUnitOfWork(contacts), calls, contacts, nowFunc,
		func() verificationcall.ID { return verificationcall.ID(ids.NewV7().String()) })
	callY := func() error {
		_, err := logCall.Handle(t.Context(), command.LogVerificationCallCommand{ContactID: y.ContactID, Outcome: verificationcall.OutcomeNoAnswer, LoggedBy: agent})
		return err
	}
	if err := callY(); !errors.Is(err, unverifiedcontact.ErrDoNotContact) {
		t.Fatalf("a call on the live twin of a marked number = %v, want ErrDoNotContact", err)
	}
	if got, _ := contacts.GetByID(t.Context(), y.ContactID); !got.DoNotContact().On || got.State() != unverifiedcontact.StateNew {
		t.Errorf("Y shows mark %v in state %s; want the number's mark on and the contact untouched", got.DoNotContact().On, got.State())
	}
	verify := command.NewVerifyUnverifiedContactHandler(platformtest.NewFakeUnitOfWork(contacts), contacts,
		platformtest.NewFakeVerificationCallRepository(), platformtest.NewFakeTierReader(), platformtest.NewFakeOutbox(), nowFunc, func() platformlead.ID { return platformlead.ID(ids.NewV7().String()) })
	if _, err := verify.Handle(t.Context(), command.VerifyUnverifiedContactCommand{ContactID: y.ContactID, VerifiedBy: agent, Tier: platformlead.TierStandard, ConsentGiven: true}); !errors.Is(err, unverifiedcontact.ErrDoNotContact) {
		t.Errorf("verify of the live twin of a marked number = %v, want ErrDoNotContact", err)
	}

	if err := setHandler(contacts).Handle(t.Context(), command.SetDoNotContactCommand{ContactID: x.ContactID, On: false, Reason: "they called us", By: agent}); err != nil {
		t.Fatal(err)
	}
	if err := callY(); err != nil {
		t.Errorf("a call on Y after the lift = %v, want it allowed", err)
	}
	if got, want := len(contacts.Numbers.DrainedEvents), 2; got != want {
		t.Errorf("register events = %d, want %d (mark and lift, each once)", got, want)
	}
}

// Marking writes only the register: no contact is written, so no event but the register's is recorded for the mark.
func TestSetDoNotContact_WritesOnlyTheRegister(t *testing.T) {
	t.Parallel()
	contacts := platformtest.NewFakeUnverifiedContactRepository()
	id, _ := seedNewContact(t, contacts)
	before := len(contacts.DrainedEvents)
	markNumber(t, contacts, id, unverifiedcontact.MembershipID(ids.NewV7().String()))
	if len(contacts.DrainedEvents) != before {
		t.Errorf("the mark wrote the contact: %d events, want %d", len(contacts.DrainedEvents), before)
	}
	if len(contacts.Numbers.DrainedEvents) != 1 {
		t.Errorf("register events = %d, want 1", len(contacts.Numbers.DrainedEvents))
	}
}
