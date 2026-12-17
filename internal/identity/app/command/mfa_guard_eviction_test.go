package command_test

import (
	"context"
	"sync"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Round 3, M-F. The writers of a person's second factor, traced:
//   - the sign-in enrolment's confirmation (pending to live),
//   - the replacement's confirmation (the held factor revoked and the new one live, one transaction),
//   - the operator's reset (revoked; it also rotates every login's stamp, which evicts the guard),
//   - not writers of liveness: the reseal (a key moves), a TOTP step or recovery code spent, the codes
//     regenerated, the lock streak.
//
// The cached session guard carries "holds a second factor", so every liveness change must reach it. The
// repository every writer goes through is wrapped with a hook ([mfa.WithLivenessHook]); the Postgres wiring
// points the hook at the guard's eviction on commit.

// heard records the people a liveness hook named.
type heard struct {
	mu     sync.Mutex
	people []string
}

func (h *heard) hook(_ context.Context, personID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.people = append(h.people, personID)
}

func (h *heard) count(personID string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, p := range h.people {
		if p == personID {
			n++
		}
	}
	return n
}

// hookedRig is the MFA rig whose factors every writer reaches through the liveness hook.
func hookedRig(t *testing.T, required bool) (mfaRig, *heard) {
	t.Helper()
	h := &heard{}
	events := &sentEvents{}
	rig := newMfaRigWith(t, required, &mfaBudget{allow: 100}, events, events, command.MfaSettings{},
		func(r mfa.Repository) mfa.Repository { return mfa.WithLivenessHook(r, h.hook) })
	return rig, h
}

func TestMfaWriters_EnrolmentConfirmedAtSignInEvictsTheGuard(t *testing.T) {
	t.Parallel()
	rig, h := hookedRig(t, true)
	p := newUUIDPerson(t)
	tn := newTenantWithSlug(t, tenant.PlatformSlug)
	rig.router.slugs = map[tenant.ID]string{tn.ID(): tenant.PlatformSlug}
	seedLoginCandidate(t, rig.wiredLoginRig, p, activeMembership(t, p, tn), staffPassword)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	ch := rig.passwordStep(t, p.ID())
	started, err := rig.handler.NewMfaEnrolment().Handle(t.Context(), ch.Challenge.Token)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if got := h.count(p.ID().String()); got != 0 {
		t.Fatalf("a pending factor reached the guard (%d times)", got)
	}
	if _, err := rig.handler.NewMfaEnrolmentConfirm().Handle(t.Context(), command.MfaEnrolmentConfirmCommand{Token: ch.Challenge.Token, Code: codeAt(t, started.Secret, *rig.clock)}); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if got := h.count(p.ID().String()); got != 1 {
		t.Fatalf("the confirmation reached the guard %d times, want 1", got)
	}
}

func TestMfaWriters_ReplacementConfirmedEvictsTheGuard(t *testing.T) {
	t.Parallel()
	rig, h := hookedRig(t, true)
	s, _, _ := signedInAt(t, rig, tenant.PlatformSlug)
	before := h.count(s.PersonID.String())
	s.StepUpAt = testNow
	started, err := rig.handler.NewMeMfaEnrolment().Handle(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.count(s.PersonID.String()); got != before {
		t.Fatalf("starting a replacement reached the guard (%d, was %d)", got, before)
	}
	if _, err := rig.handler.NewMeMfaEnrolmentConfirm().Handle(t.Context(), command.MeMfaEnrolmentConfirmCommand{Session: s, Code: codeAt(t, started.Secret, testNow)}); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if got := h.count(s.PersonID.String()); got <= before {
		t.Fatalf("the replacement's confirmation reached the guard %d times (was %d), want at least once", got, before)
	}
}

func TestMfaWriters_AnOperatorResetsRevocationEvictsTheGuard(t *testing.T) {
	t.Parallel()
	// the revocation the reset handler makes (revokeOne: UpdateByID with Factor.Revoke), through the same wrapped repository
	rig, h := hookedRig(t, false)
	s, _, _ := signedInWithFactor(t, rig)
	live, err := rig.factors.GetLive(t.Context(), s.PersonID.String())
	if err != nil {
		t.Fatal(err)
	}
	wrapped := mfa.WithLivenessHook(rig.factors, h.hook)
	before := h.count(s.PersonID.String())
	if err := wrapped.UpdateByID(t.Context(), live.ID(), func(f *mfa.Factor) (bool, error) {
		return true, f.Revoke("mfa_reset", "operator", testNow)
	}); err != nil {
		t.Fatal(err)
	}
	if got := h.count(s.PersonID.String()); got != before+1 {
		t.Fatalf("the revocation reached the guard %d times (was %d), want once more", got, before)
	}
}

// What does not change whether a person holds a live factor does not evict: a code spent, a lock streak.
func TestMfaWriters_AWriteThatLeavesLivenessAloneEvictsNothing(t *testing.T) {
	t.Parallel()
	rig, h := hookedRig(t, false)
	s, _, secret := signedInWithFactor(t, rig)
	before := h.count(s.PersonID.String())
	ch := rig.passwordStep(t, s.PersonID)
	if _, err := rig.handler.NewMfaLogin().Handle(t.Context(), command.MfaLoginCommand{Token: ch.Challenge.Token, Code: codeAt(t, secret, testNow.Add(mfa.Period))}); err != nil {
		t.Fatalf("a sign-in: %v", err)
	}
	if got := h.count(s.PersonID.String()); got != before {
		t.Fatalf("spending a code reached the guard (%d, was %d)", got, before)
	}
}
