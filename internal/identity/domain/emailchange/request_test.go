package emailchange_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

var t0 = time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)

const (
	tA        = tenant.ID("0190a000-0000-7000-8000-00000000000a")
	requester = membership.ID("0190a000-0000-7000-8000-000000000011")
	admin     = membership.ID("0190a000-0000-7000-8000-000000000012")
	who       = person.ID("0190a000-0000-7000-8000-000000000511")
	staff     = person.ID("0190a000-0000-7000-8000-000000000999")
)

func addr(t *testing.T, s string) email.Address {
	t.Helper()
	a, err := email.New(s)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func pending(t *testing.T) *emailchange.Request {
	t.Helper()
	r, err := emailchange.New("0190a000-0000-7000-8000-000000000001", tA, requester, who,
		addr(t, "old@example.com"), addr(t, "new@example.com"), "  I married and changed my name  ", emailchange.ApproverCompany, 50, t0)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestNew_RecordsAPendingRequest(t *testing.T) {
	t.Parallel()
	r := pending(t)
	if r.State() != emailchange.StatePending || r.Reason() != "I married and changed my name" || r.NewEmail().String() != "new@example.com" {
		t.Fatalf("got %s %q %s", r.State(), r.Reason(), r.NewEmail())
	}
	evs := r.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("events %d, want 1", len(evs))
	}
	// The requester's rank rides the event: the approvers are told who may decide it (ACR-I4).
	if ev, ok := evs[0].(emailchange.RequestedEvent); !ok || ev.Approver != emailchange.ApproverCompany || ev.PersonID != who || ev.RequesterRank != 50 {
		t.Fatalf("event %#v", evs[0])
	}
}

func TestNew_Refusals(t *testing.T) {
	t.Parallel()
	old, nw := addr(t, "old@example.com"), addr(t, "new@example.com")
	cases := []struct {
		name     string
		cur, new email.Address
		reason   string
		approver emailchange.Approver
		want     error
	}{
		{"same email", old, old, "reason", emailchange.ApproverCompany, emailchange.ErrSameEmail},
		{"no reason", old, nw, "   ", emailchange.ApproverCompany, emailchange.ErrInvalid},
		{"long reason", old, nw, strings.Repeat("x", emailchange.MaxReasonLength+1), emailchange.ApproverCompany, emailchange.ErrInvalid},
		{"unknown approver", old, nw, "reason", "boss", emailchange.ErrInvalid},
		{"no new email", old, email.Address{}, "reason", emailchange.ApproverCompany, emailchange.ErrInvalid},
	}
	for _, c := range cases {
		_, err := emailchange.New("0190a000-0000-7000-8000-000000000001", tA, requester, who, c.cur, c.new, c.reason, c.approver, 50, t0)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}
}

// Re-review 2 RR2-M5: a requester who comes to hold a rank only staff decide (a company owner, a
// super-admin member) after asking has their pending company request moved to staff, once,
// with the event staff are told by; a staff request or a decided one stays as it is.
func TestRouteToStaff(t *testing.T) {
	t.Parallel()
	r := pending(t)
	r.PullEvents()
	if !r.RouteToStaff(t0.Add(time.Minute)) {
		t.Fatal("a pending company request was not moved to staff")
	}
	if r.Approver() != emailchange.ApproverPlatform || !r.UpdatedAt().Equal(t0.Add(time.Minute)) || r.State() != emailchange.StatePending {
		t.Fatalf("got approver %s, updated %v, state %s", r.Approver(), r.UpdatedAt(), r.State())
	}
	evs := r.PullEvents()
	ev, ok := evs[0].(emailchange.ReroutedEvent)
	if len(evs) != 1 || !ok || ev.RequestID != r.ID() || ev.TenantID != tA || ev.RequesterMembershipID != requester || ev.PersonID != who || !ev.At.Equal(t0.Add(time.Minute)) {
		t.Fatalf("events %#v", evs)
	}
	if r.RouteToStaff(t0.Add(time.Hour)) || len(r.PullEvents()) != 0 {
		t.Fatal("a staff request moved again")
	}

	decided := pending(t)
	if err := decided.Deny(emailchange.Decider{Membership: admin}, "no", t0); err != nil {
		t.Fatal(err)
	}
	decided.PullEvents()
	if decided.RouteToStaff(t0) || decided.Approver() != emailchange.ApproverCompany || len(decided.PullEvents()) != 0 {
		t.Fatal("a decided request moved to staff")
	}
}

func TestDecisions(t *testing.T) {
	t.Parallel()
	t.Run("approve by a company admin", func(t *testing.T) {
		t.Parallel()
		r := pending(t)
		r.PullEvents()
		if err := r.Approve(emailchange.Decider{Membership: admin}, t0.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if r.State() != emailchange.StateApproved || r.DecidedBy().Membership != admin || !r.DecidedAt().Equal(t0.Add(time.Hour)) {
			t.Fatalf("got %s %v %v", r.State(), r.DecidedBy(), r.DecidedAt())
		}
		if _, ok := r.PullEvents()[0].(emailchange.ApprovedEvent); !ok {
			t.Fatal("ApprovedEvent not recorded")
		}
		if err := r.Deny(emailchange.Decider{Membership: admin}, "no", t0); !errors.Is(err, emailchange.ErrNotPending) {
			t.Fatalf("second decision: %v", err)
		}
	})
	t.Run("deny by staff needs a reason", func(t *testing.T) {
		t.Parallel()
		r := pending(t)
		if err := r.Deny(emailchange.Decider{Person: staff}, " ", t0); !errors.Is(err, emailchange.ErrInvalid) {
			t.Fatalf("empty reason: %v", err)
		}
		if err := r.Deny(emailchange.Decider{Person: staff}, "Not your address", t0); err != nil {
			t.Fatal(err)
		}
		if r.State() != emailchange.StateDenied || r.DecisionReason() != "Not your address" || r.DecidedBy().Person != staff {
			t.Fatalf("got %s %q", r.State(), r.DecisionReason())
		}
	})
	t.Run("nobody decides their own", func(t *testing.T) {
		t.Parallel()
		r := pending(t)
		if err := r.Approve(emailchange.Decider{Membership: requester}, t0); !errors.Is(err, emailchange.ErrSelfDecision) {
			t.Fatalf("requester: %v", err)
		}
		if err := r.Approve(emailchange.Decider{Person: who}, t0); !errors.Is(err, emailchange.ErrSelfDecision) {
			t.Fatalf("requester's person: %v", err)
		}
		if err := r.Approve(emailchange.Decider{}, t0); !errors.Is(err, emailchange.ErrInvalid) {
			t.Fatalf("no decider: %v", err)
		}
		if err := r.Approve(emailchange.Decider{Membership: admin, Person: staff}, t0); !errors.Is(err, emailchange.ErrInvalid) {
			t.Fatalf("two deciders: %v", err)
		}
	})
	t.Run("cancel records its cause", func(t *testing.T) {
		t.Parallel()
		r := pending(t)
		r.PullEvents()
		if err := r.Cancel("bored", requester, t0); !errors.Is(err, emailchange.ErrInvalid) {
			t.Fatalf("unknown cause: %v", err)
		}
		if err := r.Cancel(emailchange.CancelRequesterLeft, admin, t0); err != nil {
			t.Fatal(err)
		}
		ev, ok := r.PullEvents()[0].(emailchange.CancelledEvent)
		if r.State() != emailchange.StateCancelled || r.CancelCause() != emailchange.CancelRequesterLeft || !ok || ev.By != admin {
			t.Fatalf("got %s %s %#v", r.State(), r.CancelCause(), ev)
		}
		if err := r.Cancel(emailchange.CancelWithdrawn, requester, t0); !errors.Is(err, emailchange.ErrNotPending) {
			t.Fatalf("cancel twice: %v", err)
		}
	})
}
