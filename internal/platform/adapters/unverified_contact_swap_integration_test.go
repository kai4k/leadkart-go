//go:build integration

// arch-test:no-synctest — two edits deadlock inside one real Postgres, which a virtual clock cannot advance.
// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer; Postgres breaks the
// deadlock after deadlock_timeout.

package adapters_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// bothClaiming holds each edit at its claim until both have loaded their contact (each then holds its old number's lock), so the
// two claims of the swap meet in a deadlock every time.
type bothClaiming struct {
	unverifiedcontact.MobileClaimer
	arrived *sync.WaitGroup
	both    <-chan struct{}
}

func (b bothClaiming) Claim(ctx context.Context, mobile string, except unverifiedcontact.ID) (*unverifiedcontact.Holder, bool, error) {
	b.arrived.Done()
	select {
	case <-b.both:
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
	return b.MobileClaimer.Claim(ctx, mobile, except)
}

// Two edits that swap two contacts' numbers take each other's lock in turn; Postgres aborts one of them (40P01). That edit answers a
// retryable write_conflict, never an unnamed failure (a 500), and the other either lands or finds the number still held.
func TestEditUnverifiedContact_ASwapDeadlockAnswersAWriteConflict(t *testing.T) {
	t.Parallel()
	rig := newSupplyRig(t)
	a, b := uniqueMobile(), uniqueMobile()
	agent := unverifiedcontact.MembershipID(ids.NewV7().String())
	x := rig.created(t, "Xavier Pharma", a)
	y := rig.created(t, "Yash Pharma", b)

	var arrived sync.WaitGroup
	arrived.Add(2)
	both := make(chan struct{})
	go func() { arrived.Wait(); close(both) }()
	claimer := bothClaiming{MobileClaimer: rig.mobiles, arrived: &arrived, both: both}

	answers := make(chan error, 2)
	for id, to := range map[unverifiedcontact.ID]string{x: b, y: a} {
		go func() {
			answers <- command.NewEditUnverifiedContactHandler(rig.tx, rig.contacts, claimer, nowUTC).
				Handle(t.Context(), command.EditUnverifiedContactCommand{ContactID: id, Form: contactForm(t, "Swapped", to), EditedBy: agent})
		}()
	}
	conflicts := 0
	for range 2 {
		err := <-answers
		var dup *unverifiedcontact.DuplicateError
		switch {
		case err == nil, errors.As(err, &dup):
		case errors.Is(err, command.ErrWriteConflict):
			conflicts++
		default:
			t.Errorf("a swap edit answered %v; want success, a duplicate or ErrWriteConflict (a 409), never a bare failure", err)
		}
	}
	if conflicts != 1 {
		t.Errorf("write conflicts = %d, want exactly the one edit Postgres aborted", conflicts)
	}
}
