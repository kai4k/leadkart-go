package command_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa/mfatest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// serverResetAudit records the audit rows of resets made on the server, or refuses them.
type serverResetAudit struct {
	rows   []command.MfaServerResetRecord
	refuse error
}

func (a *serverResetAudit) RecordMfaServerReset(_ context.Context, r command.MfaServerResetRecord) error {
	if a.refuse != nil {
		return a.refuse
	}
	a.rows = append(a.rows, r)
	return nil
}

// serverResetRig is the command over a person who holds a factor, a pending replacement, a standing lock on
// their codes and an open session.
type serverResetRig struct {
	*credWorld
	factors *mfatest.FakeRepository
	codes   *mfatest.FakeCodeCounts
	events  *sentEvents
	audit   *serverResetAudit
	who     person.ID
}

func newServerResetRig(t *testing.T) serverResetRig {
	t.Helper()
	w := newCredWorld(t)
	m := w.member(t)
	w.withPassword(t, m)
	owner, err := person.New(m.PersonID(), serverResetEmail(t, "owner@example.test"), "Sole", "Owner", testNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.persons.Add(t.Context(), owner); err != nil {
		t.Fatal(err)
	}
	r := serverResetRig{credWorld: w, factors: mfatest.NewFakeRepository(), codes: mfatest.NewFakeCodeCounts(),
		events: &sentEvents{}, audit: &serverResetAudit{}, who: m.PersonID()}
	seedConfirmedFactor(t, r.factors, r.who.String())
	pending, err := mfa.NewFactor("0190b000-0000-7000-8000-00000000fa02", r.who.String(), "", []byte("0123456789abcdefghij"), testBox, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.factors.Add(t.Context(), pending); err != nil {
		t.Fatal(err)
	}
	for range mfa.CodesPerLock {
		if _, err := r.codes.Register(t.Context(), r.who.String(), mfa.StandardCodeLockPolicy(), testNow); err != nil {
			t.Fatal(err)
		}
	}
	seedFamilyIn(t, w.families, r.who, m.TenantID())
	return r
}

func (r serverResetRig) handler() command.MfaServerResetHandler {
	return command.NewMfaServerResetHandler(
		command.NewMfaResetHandler(r.guard, r.members, r.logins, r.families, r.factors, r.codes, r.events, awClock, testNewStamp), r.personsRepo(), r.audit)
}

func serverResetEmail(t *testing.T, raw string) email.Address {
	t.Helper()
	a, err := email.New(raw)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// Round 5, F2: a sole super user who lost the phone and the codes has nobody to reset them. The command run
// on the server does what the staff reset does (one rule, one function), names no person as its actor, leaves
// its audit row in the transaction, and never touches a password.
func TestMfaServerReset_DoesWhatTheStaffResetDoesAndLeavesThePasswordAlone(t *testing.T) {
	t.Parallel()
	r := newServerResetRig(t)
	m, err := r.members.ListAllForPerson(t.Context(), r.who)
	if err != nil || len(m) != 1 {
		t.Fatalf("memberships: %d, %v", len(m), err)
	}
	live, err := r.factors.GetLive(t.Context(), r.who.String())
	if err != nil {
		t.Fatal(err)
	}
	before := r.loginOf(t, m[0].ID())

	done, err := r.handler().Handle(t.Context(), command.MfaServerResetCommand{
		Email: serverResetEmail(t, "owner@example.test"), Reason: " lost phone, sole super user "})
	if err != nil {
		t.Fatalf("reset: %v", err)
	}
	if done != (command.MfaServerReset{PersonID: r.who, Name: "Sole Owner", FactorID: string(live.ID()), Logins: 1}) {
		t.Fatalf("it says it did %+v", done)
	}
	if _, err := r.factors.GetLive(t.Context(), r.who.String()); !errors.Is(err, mfa.ErrFactorNotFound) {
		t.Fatalf("live factor after the reset: %v, want none", err)
	}
	if _, err := r.factors.GetPending(t.Context(), r.who.String()); !errors.Is(err, mfa.ErrFactorNotFound) {
		t.Fatalf("pending factor after the reset: %v, want none", err)
	}
	if c, err := r.codes.Get(t.Context(), r.who.String()); err != nil || c != (mfa.CodeCount{}) {
		t.Fatalf("count after the reset: %+v (%v), want none", c, err)
	}
	after := r.loginOf(t, m[0].ID())
	if after.stamp == before.stamp {
		t.Fatal("the login's stamp did not rotate: its access tokens go on")
	}
	if before.stamp = after.stamp; after != before {
		t.Fatalf("the login changed beyond its stamp: %+v, want %+v", after, before)
	}
	open, err := r.families.ListActiveForPerson(t.Context(), r.who)
	if err != nil || len(open) != 0 {
		t.Fatalf("%d open sessions after the reset (%v), want none", len(open), err)
	}
	if want := (command.MfaServerResetRecord{PersonID: r.who.String(), FactorID: string(live.ID()), Reason: "lost phone, sole super user", At: testNow}); len(r.audit.rows) != 1 || r.audit.rows[0] != want {
		t.Fatalf("audit rows %+v, want %+v", r.audit.rows, want)
	}
	if len(r.events.got) != 1 {
		t.Fatalf("%d events, want the person's notice", len(r.events.got))
	}
	evt, ok := r.events.got[0].(integrationevents.MfaResetV1)
	if !ok || evt.PersonID.String() != r.who.String() || evt.NotifyMembershipID != m[0].ID().String() || evt.ByPersonID != [16]byte{} {
		t.Fatalf("event %+v, want the person told and no person named as the one who did it", r.events.got[0])
	}
}

func TestMfaServerReset_Refusals(t *testing.T) {
	t.Parallel()
	const why = "lost phone, sole super user"
	for name, c := range map[string]struct {
		email, reason string
		prepare       func(t *testing.T, r serverResetRig)
		want          error
	}{
		"no reason":     {email: "owner@example.test", want: command.ErrMfaResetReason},
		"short reason":  {email: "owner@example.test", reason: "  lost it  ", want: command.ErrMfaResetReason},
		"unknown email": {email: "nobody@example.test", reason: why, want: command.ErrPersonNotFound},
		"no factor held": {email: "owner@example.test", reason: why, want: command.ErrMfaNotEnrolled, prepare: func(t *testing.T, r serverResetRig) {
			t.Helper()
			if _, err := r.handler().Handle(t.Context(), command.MfaServerResetCommand{Email: serverResetEmail(t, "owner@example.test"), Reason: why}); err != nil {
				t.Fatal(err)
			}
		}},
		"an audit row that cannot be written": {email: "owner@example.test", reason: why, want: errAuditDown, prepare: func(_ *testing.T, r serverResetRig) {
			r.audit.refuse = errAuditDown
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newServerResetRig(t)
			if c.prepare != nil {
				c.prepare(t, r)
			}
			rows := len(r.audit.rows)
			_, err := r.handler().Handle(t.Context(), command.MfaServerResetCommand{Email: serverResetEmail(t, c.email), Reason: c.reason})
			if !errors.Is(err, c.want) {
				t.Fatalf("%v, want %v", err, c.want)
			}
			if len(r.audit.rows) != rows {
				t.Fatal("a refused reset left an audit row")
			}
		})
	}
}

var errAuditDown = errors.New("audit down")

// Review sec2 M-9: a stolen operator session alone cannot reset a staff member's factor, and only a super
// user may reset one at all (ADR 0078).
func TestMfaResetHandler_StaffNeedASuperUserWhoHasSteppedUp(t *testing.T) {
	t.Parallel()
	r := newServerResetRig(t)
	if err := r.members.Add(t.Context(), membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(awID(9011)), PersonID: r.who,
		TenantID: tenancy.ID(awID(9000)), Status: membership.StatusActive, JoinedAt: testNow})); err != nil {
		t.Fatal(err)
	}
	h := command.NewMfaResetHandler(r.guard, r.members, r.logins, r.families, r.factors, r.codes, r.events, awClock, testNewStamp).
		WithStepUp(command.StepUpGate{Factors: r.factors, Required: true})
	cmd := command.MfaResetCommand{PersonID: r.who, Reason: "lost phone, ticket 4412", Actor: staffActor(t, true, person.ID(awID(9010))), StepUpAt: awClock().Add(-6 * time.Minute)}
	if err := h.Handle(t.Context(), cmd); !errors.Is(err, command.ErrStepUpRequired) {
		t.Fatalf("a stale step-up: %v, want ErrStepUpRequired", err)
	}
	cmd.Actor, cmd.StepUpAt = staffActor(t, false, person.ID(awID(9010))), awClock()
	if err := h.Handle(t.Context(), cmd); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Fatalf("a non-super operator on staff: %v, want ErrInsufficientRank", err)
	}
	if _, err := r.factors.GetLive(t.Context(), r.who.String()); err != nil {
		t.Fatalf("a refused reset kept no factor: %v", err)
	}
}
