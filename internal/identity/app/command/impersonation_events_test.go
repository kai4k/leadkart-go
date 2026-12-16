package command_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/impersonation"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// failingEvents refuses every event, as an outbox that cannot be written would.
type failingEvents struct{}

func (failingEvents) EnqueueInTx(context.Context, ...integrationevents.Event) error {
	return errors.New("outbox unavailable")
}

const eventsOperator = "11111111-1111-4111-8111-111111111111"

func openTarget(t *testing.T) (*tenanttest.FakeRepository, tenant.ID) {
	t.Helper()
	tenants := newFakeTenantRepo()
	tn := newTenant(t)
	if err := tn.Activate(testNow); err != nil {
		t.Fatalf("Activate: %v", err)
	}
	if err := tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	return tenants, tn.ID()
}

// Review AUD C-1: opening a session writes identity.impersonation_started.v1 (operator, session,
// company, reason, expiry, the operator's Super Admin flag) with the session, and the session token
// carries the flag in its act claim.
func TestCreateImpersonationSession_WritesTheStartEvent(t *testing.T) {
	t.Parallel()
	tenants, targetID := openTarget(t)
	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow })
	events := &sentEvents{}
	issuer := newImpersonationIssuer(t)
	h := command.NewCreateImpersonationSessionHandler(store, fakeUoW{}, events, tenants, issuer, func() time.Time { return testNow })
	target := targetID.String()
	res, err := h.Handle(t.Context(), command.CreateImpersonationSessionCommand{
		OperatorID: eventsOperator, OperatorSecurityStamp: "stamp", OperatorSessionID: operatorSession,
		TargetTenantID: targetID, Reason: "  investigate ticket 4412  ", Duration: 30 * time.Minute, OperatorIsSuperUser: true,
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(events.got) != 1 {
		t.Fatalf("events = %+v, want exactly the start event", events.got)
	}
	got, ok := events.got[0].(integrationevents.ImpersonationStartedV1)
	if !ok || got.SessionID.String() != res.SessionID || got.OperatorPersonID.String() != eventsOperator || got.TargetTenantID.String() != target ||
		got.Reason != "investigate ticket 4412" || !got.OperatorIsSuperUser || !got.ExpiresAtUTC.Equal(res.ExpiresAtUTC) || !got.OccurredAtUTC.Equal(testNow) {
		t.Fatalf("start event = %+v", events.got[0])
	}
	claims, err := issuer.Verify(res.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if claims.IsSuperUser || claims.Act == nil || !claims.Act.SuperUser {
		t.Fatalf("token: is_super_user %v act %+v, want the downgraded token carrying act.su", claims.IsSuperUser, claims.Act)
	}
	// review AUD N-2: the session keeps the flag for an end no request carries (expiry, stamp, sign-in)
	if stored, err := store.GetByID(t.Context(), res.SessionID); err != nil || !stored.OperatorIsSuperUser() {
		t.Fatalf("stored session %+v %v, want it to keep the operator's Super Admin flag", stored, err)
	}
}

// Fail closed: when the start event cannot be written, no session is left and no token leaves.
func TestCreateImpersonationSession_NoStartEventNoSession(t *testing.T) {
	t.Parallel()
	tenants, targetID := openTarget(t)
	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow })
	h := command.NewCreateImpersonationSessionHandler(store, fakeUoW{}, failingEvents{}, tenants, newImpersonationIssuer(t), func() time.Time { return testNow })
	res, err := h.Handle(t.Context(), command.CreateImpersonationSessionCommand{
		OperatorID: eventsOperator, OperatorSecurityStamp: "stamp", OperatorSessionID: operatorSession,
		TargetTenantID: targetID, Reason: "investigate ticket 4412",
	})
	if err == nil || res.AccessToken != "" {
		t.Fatalf("Handle = %+v, %v; want an error and no token", res, err)
	}
	if left, _ := store.ListByOperator(t.Context(), eventsOperator); len(left) != 0 {
		t.Fatalf("sessions left = %d, want none", len(left))
	}
}

// Ending a session writes identity.impersonation_ended.v1 and names the company; when the event
// cannot be written the session stays open.
func TestEndImpersonationSession_WritesTheEndEventOrStaysOpen(t *testing.T) {
	t.Parallel()
	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow })
	sessionID := seedSession(t, store, eventsOperator)

	failing := command.NewEndImpersonationSessionHandler(store, fakeUoW{}, failingEvents{}, func() time.Time { return testNow })
	if _, err := failing.Handle(t.Context(), command.EndImpersonationSessionCommand{OperatorID: eventsOperator, SessionID: sessionID}); err == nil {
		t.Fatal("ended with no event")
	}
	if _, err := store.GetByID(t.Context(), sessionID); err != nil {
		t.Fatalf("the session is gone after a failed end event: %v", err)
	}

	events := &sentEvents{}
	h := command.NewEndImpersonationSessionHandler(store, fakeUoW{}, events, func() time.Time { return testNow.Add(time.Minute) })
	res, err := h.Handle(t.Context(), command.EndImpersonationSessionCommand{OperatorID: eventsOperator, SessionID: sessionID, OperatorIsSuperUser: true})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !res.Ended || res.TargetTenantID != "22222222-2222-2222-2222-222222222222" {
		t.Fatalf("result = %+v, want ended in the seeded company", res)
	}
	if _, err := store.GetByID(t.Context(), sessionID); !errors.Is(err, impersonation.ErrSessionNotFound) {
		t.Fatalf("the session is still open: %v", err)
	}
	if len(events.got) != 1 {
		t.Fatalf("events = %+v, want exactly the end event", events.got)
	}
	got, ok := events.got[0].(integrationevents.ImpersonationEndedV1)
	if !ok || got.SessionID.String() != sessionID || got.OperatorPersonID.String() != eventsOperator ||
		got.TargetTenantID.String() != res.TargetTenantID || got.Reason != "investigate-customer-issue-ticket-1234" ||
		got.EndReason != string(impersonation.EndedByOperator) || !got.OperatorIsSuperUser || !got.OccurredAtUTC.Equal(testNow.Add(time.Minute)) {
		t.Fatalf("end event = %+v", events.got[0])
	}

	// nothing of the caller's to end: no event, not ended
	events.got = nil
	if res, err := h.Handle(t.Context(), command.EndImpersonationSessionCommand{OperatorID: eventsOperator, SessionID: sessionID}); err != nil || res.Ended || len(events.got) != 0 {
		t.Fatalf("second end = %+v %v events %d, want a no-op", res, err, len(events.got))
	}
}

// committedButLost is a unit of work whose commit outcome is unknown: the work ran (the event is in
// the transaction) and the commit answered an error, as a lost connection after COMMIT would.
type committedButLost struct{}

func (committedButLost) WithinTx(ctx context.Context, _ pg.TxScope, fn func(context.Context) error) error {
	if err := fn(ctx); err != nil {
		return err
	}
	return errors.New("commit: connection reset")
}

// Review AUD N-2: once the end event is in the transaction, an error from the commit may mean it was
// committed: the trail may already say "ended", so the session stays ended (the safe direction), it is
// never put back.
func TestEndImpersonationSession_AnAmbiguousCommitLeavesTheSessionEnded(t *testing.T) {
	t.Parallel()
	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow })
	sessionID := seedSession(t, store, eventsOperator)
	h := command.NewEndImpersonationSessionHandler(store, committedButLost{}, &sentEvents{}, func() time.Time { return testNow })
	if _, err := h.Handle(t.Context(), command.EndImpersonationSessionCommand{OperatorID: eventsOperator, SessionID: sessionID}); err == nil {
		t.Fatal("an unknown commit outcome answered success")
	}
	if _, err := store.GetByID(t.Context(), sessionID); !errors.Is(err, impersonation.ErrSessionNotFound) {
		t.Fatalf("the session was put back after its end event may have committed: %v", err)
	}
}

// Review AUD N-2: a session the process ends itself (expired, the operator's stamp rotated, the
// operator signed in elsewhere) leaves identity.impersonation_ended.v1 with that reason and the
// operator's super flag the session kept.
func TestImpersonationEndRecorder_WritesTheEndEventWithItsReason(t *testing.T) {
	t.Parallel()
	sess, err := impersonation.NewSession(eventsOperator, "22222222-2222-2222-2222-222222222222", "investigate-customer-issue-ticket-1234",
		30*time.Minute, testNow)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	sess = sess.WithOperatorSuperUser(true)
	events := &sentEvents{}
	rec := command.NewImpersonationEndRecorder(fakeUoW{}, events, func() time.Time { return testNow.Add(time.Hour) })
	for _, why := range []impersonation.EndReason{impersonation.EndExpired, impersonation.EndStampRotated, impersonation.EndSignedInElsewhere} {
		events.got = nil
		if err := rec.Record(t.Context(), sess, why); err != nil {
			t.Fatalf("Record(%s): %v", why, err)
		}
		got, ok := events.got[0].(integrationevents.ImpersonationEndedV1)
		if len(events.got) != 1 || !ok || got.SessionID.String() != sess.ID() || got.EndReason != string(why) || !got.OperatorIsSuperUser ||
			got.Reason != sess.Reason() || !got.OccurredAtUTC.Equal(testNow.Add(time.Hour)) {
			t.Fatalf("%s: events = %+v", why, events.got)
		}
	}
	if err := command.NewImpersonationEndRecorder(fakeUoW{}, failingEvents{}, func() time.Time { return testNow }).Record(t.Context(), sess, impersonation.EndExpired); err == nil {
		t.Fatal("an end event that could not be written answered success")
	}
}
