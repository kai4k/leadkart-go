package person_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// One device at a time (owner decision 2026-11-29): a person has at most one current
// session. Starting one makes it THE session and records which one it replaced, so the
// cached session guard is evicted and every token of the earlier one is refused.
func TestStartSession_MakesItTheOneSessionAndNamesTheOneItReplaced(t *testing.T) {
	t.Parallel()
	p := newPerson(t)
	_ = p.PullEvents()
	if !p.CurrentSession().IsZero() {
		t.Fatalf("a new person has session %q, want none", p.CurrentSession())
	}

	if err := p.StartSession("family-a", inCompany, testNow); err != nil {
		t.Fatal(err)
	}
	if p.CurrentSession() != "family-a" {
		t.Fatalf("current session = %q, want family-a", p.CurrentSession())
	}
	first := p.PullEvents()
	if len(first) != 1 {
		t.Fatalf("%d events, want 1", len(first))
	}
	if e, ok := first[0].(person.SessionStartedEvent); !ok || e.SessionID != "family-a" || !e.PreviousSessionID.IsZero() || e.PersonID != p.ID() || !e.At.Equal(testNow) {
		t.Fatalf("event = %#v, want SessionStarted(family-a) with no previous session", first[0])
	}

	if err := p.StartSession("family-b", inCompany, testNow); err != nil {
		t.Fatal(err)
	}
	if p.CurrentSession() != "family-b" {
		t.Fatalf("current session = %q, want family-b (the last sign-in wins)", p.CurrentSession())
	}
	second := p.PullEvents()
	if e, ok := second[0].(person.SessionStartedEvent); !ok || e.SessionID != "family-b" || e.PreviousSessionID != "family-a" {
		t.Fatalf("event = %#v, want SessionStarted(family-b) replacing family-a", second[0])
	}
}

// inCompany is the company a test session opens in.
var inCompany = person.SessionCompany{TenantID: "tenant-x", MembershipID: "membership-x"}

// Owner decision 4 (2026-12-08): every sign-in names the company it lands in, so each other
// company that still has the person can be told they signed in elsewhere.
func TestStartSession_NamesTheCompanyItOpensIn(t *testing.T) {
	t.Parallel()
	p := newPerson(t)
	_ = p.PullEvents()
	if err := p.StartSession("family-a", inCompany, testNow); err != nil {
		t.Fatal(err)
	}
	events := p.PullEvents()
	if e, ok := events[0].(person.SessionStartedEvent); !ok || e.Company != inCompany {
		t.Fatalf("event = %#v, want SessionStarted in %+v", events[0], inCompany)
	}
}

func TestStartSession_Refusals(t *testing.T) {
	t.Parallel()
	for name, in := range map[string]person.SessionCompany{
		"no company":    {MembershipID: "membership-x"},
		"no membership": {TenantID: "tenant-x"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newPerson(t)
			if err := p.StartSession("family-a", in, testNow); !errors.Is(err, person.ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
		})
	}
	t.Run("no session id", func(t *testing.T) {
		t.Parallel()
		p := newPerson(t)
		if err := p.StartSession("", inCompany, testNow); !errors.Is(err, person.ErrInvalid) {
			t.Fatalf("err = %v, want ErrInvalid", err)
		}
	})
	t.Run("a person who may not sign in", func(t *testing.T) {
		t.Parallel()
		p := newPerson(t)
		if err := p.GloballySuspend("fraud review", testNow); err != nil {
			t.Fatal(err)
		}
		_ = p.PullEvents()
		if err := p.StartSession("family-a", inCompany, testNow); !errors.Is(err, person.ErrInvalid) {
			t.Fatalf("err = %v, want ErrInvalid", err)
		}
		if !p.CurrentSession().IsZero() || len(p.PullEvents()) != 0 {
			t.Fatal("a refused start changed the person or recorded an event")
		}
	})
}

// Signing out of the current session ends it at once (review PSR-M3): the person is
// left with no session, so the access tokens of the signed-out device are refused on
// their very next request instead of living out their ten minutes. Ending any other
// session (already replaced, or never the current one) changes nothing.
func TestEndSession_EndsOnlyTheCurrentSession(t *testing.T) {
	t.Parallel()
	p := newPerson(t)
	if err := p.StartSession("family-a", inCompany, testNow); err != nil {
		t.Fatal(err)
	}
	_ = p.PullEvents()

	if p.EndSession("family-b", testNow) || p.EndSession("", testNow) {
		t.Fatal("ending a session that is not the current one reported a change")
	}
	if p.CurrentSession() != "family-a" || len(p.PullEvents()) != 0 {
		t.Fatalf("current session = %q, want family-a untouched and no event", p.CurrentSession())
	}

	if !p.EndSession("family-a", testNow) {
		t.Fatal("ending the current session reported no change")
	}
	if !p.CurrentSession().IsZero() {
		t.Fatalf("current session = %q, want none", p.CurrentSession())
	}
	events := p.PullEvents()
	if len(events) != 1 {
		t.Fatalf("%d events, want 1", len(events))
	}
	if e, ok := events[0].(person.SessionEndedEvent); !ok || e.SessionID != "family-a" || e.PersonID != p.ID() || !e.At.Equal(testNow) {
		t.Fatalf("event = %#v, want SessionEnded(family-a)", events[0])
	}
	if p.EndSession("family-a", testNow) {
		t.Fatal("ending an ended session again reported a change")
	}
}

// The current session survives the persistence round trip.
func TestUnmarshalFromDB_KeepsTheCurrentSession(t *testing.T) {
	t.Parallel()
	p := person.UnmarshalFromDB(person.Snapshot{ID: newID(t), CurrentSession: "family-a"})
	if p.CurrentSession() != "family-a" || len(p.PullEvents()) != 0 {
		t.Fatalf("current session = %q (events %v), want family-a and no events", p.CurrentSession(), p.PullEvents())
	}
}
