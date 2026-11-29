package command_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

type fakeRetryReads struct{ ho *command.HandoverToRetry }

func (f fakeRetryReads) LatestForRetry(context.Context, tenant.ID, membership.ID) (*command.HandoverToRetry, error) {
	return f.ho, nil
}

type sentEvents struct{ got []integrationevents.Event }

func (s *sentEvents) EnqueueInTx(_ context.Context, ev ...integrationevents.Event) error {
	s.got = append(s.got, ev...)
	return nil
}

// LVR-I4: a hand-over that needs attention (a kind has not reported within the bound) is retried by
// re-sending its stored plan to the kinds that never reported, and the retry is recorded (the bound
// restarts); one that is running, settled or just retried is left alone; a member with none is 404;
// a caller without rank over the member is refused.
func TestRetryHandover_ReSendsTheStoredPlanOnlyWhenItNeedsAttention(t *testing.T) {
	t.Parallel()
	plan, err := json.Marshal(integrationevents.MemberHandoverPlan{HandoverID: uuid.New(), To: "manager", Reason: "Left the company: resigned"})
	if err != nil {
		t.Fatal(err)
	}
	stalled := &command.HandoverToRetry{ID: "0190a000-0000-7000-8000-0000000000e1", Plan: plan, Missing: []string{"tasks"}, Since: awClock().Add(-20 * time.Minute)}
	for name, c := range map[string]struct {
		ho      *command.HandoverToRetry
		actor   func(w *handoverWorld) authority.Actor
		err     error
		retried bool
	}{
		"needs attention": {ho: stalled, retried: true},
		"still running":   {ho: &command.HandoverToRetry{ID: stalled.ID, Plan: plan, Missing: []string{"tasks"}, Since: awClock().Add(-5 * time.Minute)}},
		"settled":         {ho: &command.HandoverToRetry{ID: stalled.ID, Plan: plan, Since: awClock().Add(-time.Hour)}},
		"none":            {err: command.ErrNoHandover},
		"no rank":         {ho: stalled, actor: func(w *handoverWorld) authority.Actor { return actorAs(t, w.exec1.ID(), authority.RankUser) }, err: authority.ErrInsufficientRank},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newHandoverWorld(t)
			sent := &sentEvents{}
			h := command.NewRetryHandoverHandler(fakeUoW{}, w.lock, w.members, w.roles, anyPersons{}, fakeRetryReads{c.ho}, w.store, sent, awClock,
				func() string { return "0190a000-0000-7000-8000-0000000000f1" })
			actor := w.adminActor(t)
			if c.actor != nil {
				actor = c.actor(w)
			}
			err := h.Handle(t.Context(), command.RetryHandoverCommand{TenantID: awTenant, MembershipID: w.leaver.ID(), Actor: actor})
			if c.err != nil {
				if !errors.Is(err, c.err) {
					t.Fatalf("err = %v, want %v", err, c.err)
				}
			} else if err != nil {
				t.Fatalf("retry: %v", err)
			}
			if got := len(w.store.retries) == 1 && len(sent.got) == 1; got != c.retried {
				t.Fatalf("retried = %v (rows %d, events %d), want %v", got, len(w.store.retries), len(sent.got), c.retried)
			}
			if !c.retried {
				return
			}
			ev, ok := sent.got[0].(integrationevents.MemberHandoverRequestedV1)
			if !ok || !ev.Wants("tasks") || ev.Wants("leads") || ev.Plan.Reason != "Left the company: resigned" || ev.MembershipID.String() != w.leaver.ID().String() {
				t.Fatalf("event %+v", sent.got[0])
			}
			if r := w.store.retries[0]; r.HandoverID != stalled.ID || r.RequestedBy.IsZero() {
				t.Fatalf("retry row %+v", r)
			}
		})
	}
}
