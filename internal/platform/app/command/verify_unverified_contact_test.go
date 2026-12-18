package command_test

import (
	"context"
	"errors"
	"github.com/leadkart/leadkart-go/internal/platform/domain/verificationcall"
	"github.com/stretchr/testify/require"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
)

func sampleForm(t *testing.T) leadform.Form {
	t.Helper()
	f, err := leadform.New(leadform.Input{
		ContactName:    "Test Pharma",
		MobileE164:     "+919876543210",
		Pincode:        "411001",
		City:           "Pune",
		District:       "Pune",
		State:          "Maharashtra",
		BusinessType:   leadform.BusinessTypePCD,
		MedicineSystem: leadform.MedicineSystemAllopathic,
		OrderValue:     leadform.OrderValueUpto25000,
		BuyTimeline:    leadform.BuyTimelineWithin15Days,
	})
	if err != nil {
		t.Fatalf("sample form: %v", err)
	}
	return f
}

func nowFunc() time.Time {
	return time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
}

// verifyFixture is a verify handler over fakes, with an in-call contact seeded.
type verifyFixture struct {
	contacts *platformtest.FakeUnverifiedContactRepository
	leads    *platformtest.FakePlatformLeadRepository
	outbox   *platformtest.FakeOutbox
	handler  command.VerifyUnverifiedContactHandler
	calls    *platformtest.FakeVerificationCallRepository
	contact  unverifiedcontact.ID
	agent    unverifiedcontact.MembershipID
}

func newVerifyFixture(t *testing.T, state func(*unverifiedcontact.UnverifiedContact) error) verifyFixture {
	t.Helper()
	contacts := platformtest.NewFakeUnverifiedContactRepository()
	leads := platformtest.NewFakePlatformLeadRepository()
	outbox := platformtest.NewFakeOutbox()
	uow := platformtest.NewFakeUnitOfWork(contacts, leads)
	agent := unverifiedcontact.MembershipID(ids.NewV7().String())
	id := unverifiedcontact.ID(ids.NewV7().String())
	c, err := unverifiedcontact.New(id, sampleForm(t), agent, nowFunc())
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := c.StartCall(nowFunc()); err != nil {
		t.Fatalf("seed start call: %v", err)
	}
	if state != nil {
		if err := state(c); err != nil {
			t.Fatalf("seed state: %v", err)
		}
	}
	if err := contacts.Add(t.Context(), c); err != nil {
		t.Fatalf("seed add: %v", err)
	}
	calls := platformtest.NewFakeVerificationCallRepository()
	h := command.NewVerifyUnverifiedContactHandler(uow, contacts, calls, platformtest.NewFakeTierReader(), outbox, nowFunc,
		func() platformlead.ID { return platformlead.ID(ids.NewV7().String()) })
	return verifyFixture{contacts: contacts, leads: leads, outbox: outbox, handler: h, calls: calls, contact: id, agent: agent}
}

func (f verifyFixture) cmd() command.VerifyUnverifiedContactCommand {
	return command.VerifyUnverifiedContactCommand{ContactID: f.contact, VerifiedBy: f.agent, Tier: platformlead.TierStandard, ConsentGiven: true}
}

func verifiedEvent(t *testing.T, outbox *platformtest.FakeOutbox) integrationevents.ContactVerifiedV1 {
	t.Helper()
	if len(outbox.Events) != 1 {
		t.Fatalf("outbox has %d events, want one ContactVerifiedV1", len(outbox.Events))
	}
	ev, ok := outbox.Events[0].(integrationevents.ContactVerifiedV1)
	if !ok {
		t.Fatalf("event is %T, want ContactVerifiedV1", outbox.Events[0])
	}
	return ev
}

// Verify without the contact's consent is refused before anything is written (the one consent question, D9 trimmed).
func TestVerify_RequiresConsent(t *testing.T) {
	t.Parallel()
	f := newVerifyFixture(t, nil)
	cmd := f.cmd()
	cmd.ConsentGiven = false
	_, err := f.handler.Handle(t.Context(), cmd)
	fe, ok := fieldcheck.Of(err)
	if !ok || fe.Field != "consent_given" || fe.Code != "consent_required" {
		t.Fatalf("err = %v, want a field refusal consent_given/required", err)
	}
	if len(f.outbox.Events) != 0 {
		t.Errorf("a refused verify enqueued %d events", len(f.outbox.Events))
	}
	if c, _ := f.contacts.GetByID(t.Context(), f.contact); c.State() != unverifiedcontact.StateInCall {
		t.Errorf("a refused verify left the contact %q", c.State())
	}
}

// Verify writes the contact and one event; the lead is the subscriber's (design call 27).
func TestVerify_WritesOnlyTheContact(t *testing.T) {
	t.Parallel()
	f := newVerifyFixture(t, nil)
	out, err := f.handler.Handle(t.Context(), f.cmd())
	if err != nil {
		t.Fatalf("handle: %v", err)
	}
	if len(f.leads.Store) != 0 {
		t.Errorf("verify wrote %d leads, want none: the lead is published by event", len(f.leads.Store))
	}
	c, _ := f.contacts.GetByID(t.Context(), f.contact)
	if c.State() != unverifiedcontact.StateVerified || c.PlatformLeadID() != out.PlatformLeadID.String() {
		t.Errorf("contact %q lead %q, want verified with the minted lead id %q", c.State(), c.PlatformLeadID(), out.PlatformLeadID)
	}
	ev := verifiedEvent(t, f.outbox)
	if ev.PlatformLeadID != out.PlatformLeadID.String() || ev.ContactID != f.contact.String() || ev.VerifiedVia != "call" ||
		ev.ConsentAskedBy != f.agent.String() || ev.ConsentAt.IsZero() || ev.VerifiedByMembershipID != f.agent.String() {
		t.Errorf("event = %+v", ev)
	}
}

// The tier's default limit and price are snapshotted at verify unless the verifier typed their own.
func TestVerify_SnapshotsTierDefaultsUnlessOverridden(t *testing.T) {
	t.Parallel()
	f := newVerifyFixture(t, nil)
	if _, err := f.handler.Handle(t.Context(), f.cmd()); err != nil {
		t.Fatalf("handle: %v", err)
	}
	ev := verifiedEvent(t, f.outbox)
	if ev.Tier != "standard" || ev.SaleLimit != 6 || ev.BasePricePaisa != 50000 || ev.PriceOverridePaisa != nil {
		t.Errorf("defaults: %+v, want standard, 6 slots, 50000 base, no override", ev)
	}

	g := newVerifyFixture(t, nil)
	limit, price := 3, int64(120000)
	cmd := g.cmd()
	cmd.SaleLimit, cmd.PriceOverridePaisa, cmd.PublicNote = &limit, &price, "  Asked for a callback in the morning  "
	if _, err := g.handler.Handle(t.Context(), cmd); err != nil {
		t.Fatalf("handle: %v", err)
	}
	ev = verifiedEvent(t, g.outbox)
	if ev.SaleLimit != 3 || ev.PriceOverridePaisa == nil || *ev.PriceOverridePaisa != 120000 || ev.BasePricePaisa != 50000 || ev.PublicNote != "Asked for a callback in the morning" {
		t.Errorf("overrides: %+v", ev)
	}
}

func TestVerify_GstVerifiedSet(t *testing.T) {
	t.Parallel()
	f := newVerifyFixture(t, nil)
	cmd := f.cmd()
	cmd.GstVerified = true
	if _, err := f.handler.Handle(t.Context(), cmd); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if ev := verifiedEvent(t, f.outbox); !ev.GstVerified {
		t.Error("gst_verified was not carried")
	}
}

func TestVerify_RefusesWhatTheTierAndBoundsRefuse(t *testing.T) {
	t.Parallel()
	zero, tooMany, free, tooDear := 0, 51, int64(0), int64(10_000_001)
	for name, tc := range map[string]struct {
		edit  func(*command.VerifyUnverifiedContactCommand)
		field string
	}{
		"unknown tier":      {func(c *command.VerifyUnverifiedContactCommand) { c.Tier = "gold" }, "tier"},
		"no tier":           {func(c *command.VerifyUnverifiedContactCommand) { c.Tier = "" }, "tier"},
		"limit of zero":     {func(c *command.VerifyUnverifiedContactCommand) { c.SaleLimit = &zero }, "sale_limit"},
		"limit over fifty":  {func(c *command.VerifyUnverifiedContactCommand) { c.SaleLimit = &tooMany }, "sale_limit"},
		"price over bounds": {func(c *command.VerifyUnverifiedContactCommand) { c.PriceOverridePaisa = &tooDear }, "price_override_paisa"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newVerifyFixture(t, nil)
			cmd := f.cmd()
			tc.edit(&cmd)
			_, err := f.handler.Handle(t.Context(), cmd)
			if fe, ok := fieldcheck.Of(err); !ok || fe.Field != tc.field || !errors.Is(err, platformlead.ErrInvalid) {
				t.Fatalf("err = %v, want a field refusal of %s", err, tc.field)
			}
		})
	}
	// a free price (0) is a valid override
	f := newVerifyFixture(t, nil)
	cmd := f.cmd()
	cmd.PriceOverridePaisa = &free
	if _, err := f.handler.Handle(t.Context(), cmd); err != nil {
		t.Errorf("a price of 0 refused: %v", err)
	}
}

func TestVerify_PromotesNewContactAndRefusesTerminalOnes(t *testing.T) {
	t.Parallel()
	f := newVerifyFixture(t, nil)
	if _, err := f.handler.Handle(t.Context(), f.cmd()); err != nil {
		t.Fatalf("first verify: %v", err)
	}
	// a second verify mints no second lead and enqueues no second event
	if _, err := f.handler.Handle(t.Context(), f.cmd()); !errors.Is(err, command.ErrContactAlreadyTerminal) {
		t.Fatalf("second verify: %v, want ErrContactAlreadyTerminal", err)
	}
	if len(f.outbox.Events) != 1 {
		t.Errorf("events = %d, want 1", len(f.outbox.Events))
	}
	rejected := newVerifyFixture(t, func(c *unverifiedcontact.UnverifiedContact) error {
		return c.MarkRejected(unverifiedcontact.ReasonOther, "test data", unverifiedcontact.MembershipID(ids.NewV7().String()), nowFunc())
	})
	if _, err := rejected.handler.Handle(t.Context(), rejected.cmd()); !errors.Is(err, command.ErrContactAlreadyTerminal) {
		t.Fatalf("verify after reject: %v, want ErrContactAlreadyTerminal", err)
	}
}

func TestVerify_ContactNotFound(t *testing.T) {
	t.Parallel()
	f := newVerifyFixture(t, nil)
	cmd := f.cmd()
	cmd.ContactID = unverifiedcontact.ID("01900000-0000-7000-8000-000000000999")
	if _, err := f.handler.Handle(t.Context(), cmd); !errors.Is(err, command.ErrContactNotFound) {
		t.Fatalf("err = %v, want ErrContactNotFound", err)
	}
}

// A failed event enqueue rolls the contact back to in_call: the contact and its event are one unit.
func TestVerify_ARolledBackUnitLeavesTheContactInCall(t *testing.T) {
	t.Parallel()
	f := newVerifyFixture(t, nil)
	failing := &downOutbox{err: errors.New("outbox down")}
	h := command.NewVerifyUnverifiedContactHandler(platformtest.NewFakeUnitOfWork(f.contacts), f.contacts, platformtest.NewFakeVerificationCallRepository(), platformtest.NewFakeTierReader(), failing, nowFunc,
		func() platformlead.ID { return platformlead.ID(ids.NewV7().String()) })
	if _, err := h.Handle(t.Context(), f.cmd()); !errors.Is(err, failing.err) {
		t.Fatalf("err = %v, want the outbox failure", err)
	}
	if c, _ := f.contacts.GetByID(t.Context(), f.contact); c.State() != unverifiedcontact.StateInCall {
		t.Errorf("contact = %q, want in_call after the rollback", c.State())
	}
}

type downOutbox struct{ err error }

func (o *downOutbox) EnqueueInTx(context.Context, ...integrationevents.Event) error { return o.err }

// A call that recorded "no consent" is not overridden by the form's box: the lead would show consent by the verifier while the call
// says No. The refusal names the field and writes nothing; a later call that answers Yes lifts it.
func TestVerify_RefusesWhenTheLatestCallRecordedNoConsent(t *testing.T) {
	t.Parallel()
	f := newVerifyFixture(t, nil)
	calls, h := f.calls, f.handler
	logCall := func(consent bool, at time.Time) {
		call, err := verificationcall.New(verificationcall.ID(ids.NewV7().String()), f.contact, verificationcall.OutcomeVerified, "", time.Time{}, time.Time{}, f.agent, at)
		require.NoError(t, err)
		require.NoError(t, call.RecordConsent(consent))
		require.NoError(t, calls.Add(t.Context(), call))
	}
	logCall(false, nowFunc())
	_, err := h.Handle(t.Context(), f.cmd())
	fe, ok := fieldcheck.Of(err)
	require.True(t, ok, "err = %v", err)
	require.Equal(t, "consent_given", fe.Field)
	require.Equal(t, "consent_declined", fe.Code)
	require.Empty(t, f.outbox.Events)

	logCall(true, nowFunc().Add(time.Hour))
	_, err = h.Handle(t.Context(), f.cmd())
	require.NoError(t, err)
}
