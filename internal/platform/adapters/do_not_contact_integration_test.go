//go:build integration

// arch-test:no-synctest — a writer blocks on a real Postgres advisory lock across the wire protocol, which a virtual clock cannot
// advance.
// arch-test:no-timeout-needed — every call uses t.Context() or a bounded context against the package's shared testcontainer;
// pgtest.RequireQueued bounds the one wait, and the holder is released.
// arch-test:no-parallel — the fixtures truncate the shared database.

package adapters_test

import (
	"context"
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/donotcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/verificationcall"
)

// The review's sequence on the real tables: X is created and rejected, Y is created on the same number, staff mark X, and a
// call on Y is refused (the register is the only holder of the mark, and Y reads it); lifting it lets the call through. The list
// and the detail of Y show the mark from the register.
func TestDoNotContact_TheMarkOfARejectedContactReachesItsLiveTwin(t *testing.T) {
	t.Parallel()
	rig := newSupplyRig(t)
	mobile := uniqueMobile()
	agent := unverifiedcontact.MembershipID(ids.NewV7().String())
	x := rig.created(t, "Xavier Pharma", mobile)
	if err := command.NewRejectUnverifiedContactHandler(rig.contacts, nowUTC).Handle(t.Context(), command.RejectUnverifiedContactCommand{ContactID: x, ReasonCode: unverifiedcontact.ReasonOther, Reason: "wrong", RejectedBy: agent}); err != nil {
		t.Fatal(err)
	}
	yOut, err := rig.create.Handle(t.Context(), command.CreateUnverifiedContactCommand{Form: contactForm(t, "Yash Pharma", mobile), CreatedBy: agent})
	if err != nil || !yOut.PreviouslyRejected {
		t.Fatalf("create Y = %+v, %v; want it allowed with the rejected warning", yOut, err)
	}
	y := yOut.ContactID
	if err := rig.setMark().Handle(t.Context(), command.SetDoNotContactCommand{ContactID: x, On: true, Reason: "asked us to stop", By: agent}); err != nil {
		t.Fatalf("mark X: %v", err)
	}

	logCall := command.NewLogVerificationCallHandler(rig.tx, adapters.NewVerificationCallRepository(platformPool(t), rig.tx), rig.contacts, nowUTC,
		func() verificationcall.ID { return verificationcall.ID(ids.NewV7().String()) })
	callY := func() error {
		_, err := logCall.Handle(t.Context(), command.LogVerificationCallCommand{ContactID: y, Outcome: verificationcall.OutcomeNoAnswer, LoggedBy: agent})
		return err
	}
	if err := callY(); !errors.Is(err, unverifiedcontact.ErrDoNotContact) {
		t.Fatalf("a call on the live twin of a marked number = %v, want ErrDoNotContact", err)
	}
	detail, err := rig.reader.GetContact(t.Context(), y)
	if err != nil || !detail.DoNotContact || detail.DoNotContactMark.Reason != "asked us to stop" || detail.DoNotContactMark.SetByID != agent.String() {
		t.Errorf("Y's detail = %+v, %v; want the number's mark", detail, err)
	}
	listScan, err := rig.reader.ListContacts(t.Context(), query.ContactSortOldest, query.ContactFilter{QMobile: mobile, NowAt: nowUTC()}, emptyCursor, 10)
	list := listScan.Rows
	if err != nil || len(list) != 2 || !list[0].DoNotContact || !list[1].DoNotContact {
		t.Errorf("the list of the number = %+v, %v; want both contacts shown marked", list, err)
	}

	if err := rig.setMark().Handle(t.Context(), command.SetDoNotContactCommand{ContactID: x, On: false, Reason: "they called us", By: agent}); err != nil {
		t.Fatalf("lift: %v", err)
	}
	if err := callY(); err != nil {
		t.Errorf("a call on Y after the lift = %v, want it allowed", err)
	}
}

// A mark racing a create of the number: the mark holds the number's lock while it writes the register, and the create queues
// behind it (Postgres reports the second writer waiting on the lock); when the mark commits the create reads it and is refused.
func TestDoNotContact_AMarkRacingACreateOfTheNumber(t *testing.T) {
	t.Parallel()
	rig := newSupplyRig(t)
	mobile := uniqueMobile()
	agent := unverifiedcontact.MembershipID(ids.NewV7().String())
	x := rig.created(t, "Xavier Pharma", mobile)

	markIn, release := make(chan struct{}), make(chan struct{})
	holder := make(chan uint32, 1)
	markDone := make(chan error, 1)
	go func() {
		held := heldNumbers{DoNotContactRepository: rig.numbers, locked: markIn, release: release, pid: holder}
		markDone <- command.NewSetDoNotContactHandler(rig.tx, rig.contacts, held, nowUTC).
			Handle(t.Context(), command.SetDoNotContactCommand{ContactID: x, On: true, Reason: "asked us to stop", By: agent})
	}()
	<-markIn
	createRan := make(chan struct{})
	createDone := make(chan error, 1)
	go func() {
		defer close(createRan)
		_, err := rig.create.Handle(t.Context(), command.CreateUnverifiedContactCommand{Form: contactForm(t, "Zed Pharma", mobile), CreatedBy: agent})
		createDone <- err
	}()
	if err := pgtest.RequireQueued(t.Context(), sharedPG.OwnerDSN(t), "%platform.mobile:%", <-holder, createRan); err != nil {
		close(release)
		t.Fatalf("the create must queue behind the mark's lock on the number: %v", err)
	}
	close(release)
	if err := <-markDone; err != nil {
		t.Fatalf("mark: %v", err)
	}
	var dup *unverifiedcontact.DuplicateError
	if err := <-createDone; !errors.Is(err, unverifiedcontact.ErrDoNotContact) && !errors.As(err, &dup) {
		t.Fatalf("the create that raced the mark = %v, want it refused", err)
	}
}

// heldNumbers wraps the register: the update callback reports the writer's backend and waits to be released, with the number's
// lock held (the register's UpdateByID takes it before the callback runs).
type heldNumbers struct {
	*adapters.DoNotContactRepository
	locked  chan struct{}
	release chan struct{}
	pid     chan<- uint32
}

func (h heldNumbers) UpdateByID(ctx context.Context, id donotcontact.ID, fn func(*donotcontact.Number) (bool, error)) error {
	return h.DoNotContactRepository.UpdateByID(ctx, id, func(n *donotcontact.Number) (bool, error) {
		if tx, ok := pg.TxFromContext(ctx); ok {
			h.pid <- tx.Conn().PgConn().PID()
		}
		close(h.locked)
		select {
		case <-h.release:
		case <-ctx.Done():
			return false, ctx.Err()
		}
		return fn(n)
	})
}

// The lead stores the last change of its number's mark it applied (the register's version and the state), and a number's leads are
// found by the number.
func TestPlatformLeadRepository_StoresTheMarkItFollowedAndFindsLeadsByNumber(t *testing.T) {
	t.Parallel()
	f := newLeadFixture(t)
	const mobile = "+919876543210" // the fixture's number
	ids, err := f.repo.LeadIDsByMobile(t.Context(), mobile)
	if err != nil || len(ids) != 1 || ids[0] != f.id {
		t.Fatalf("leads of the number = %v, %v; want the fixture's lead", ids, err)
	}
	if other, err := f.repo.LeadIDsByMobile(t.Context(), "+919876500000"); err != nil || len(other) != 0 {
		t.Errorf("leads of another number = %v, %v; want none", other, err)
	}
	follow := func(version int64, on bool) {
		t.Helper()
		err := f.repo.UpdateByID(t.Context(), f.id, func(l *platformlead.PlatformLead) (bool, error) {
			return l.FollowDoNotContact(version, on, nowUTC())
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	follow(2, true)
	listing := func() platformlead.ListingSnapshot {
		t.Helper()
		var li platformlead.ListingSnapshot
		err := f.tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
			got, err := f.repo.GetByID(ctx, f.id)
			if err == nil {
				li = got.Listing()
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return li
	}
	if li := listing(); li.DoNotContactVersion != 2 || !li.DoNotContactOn || li.State != platformlead.Unlisted || li.UnlistedReason != platformlead.UnlistedForDoNotContact {
		t.Errorf("after on v2 the lead = %+v, want version 2, on, unlisted for do_not_contact", li)
	}
	follow(1, false) // older than what the lead applied: nothing is written
	if li := listing(); li.DoNotContactVersion != 2 || !li.DoNotContactOn {
		t.Errorf("after a stale off v1 the lead = %+v, want it unchanged at version 2, on", li)
	}
	follow(3, false)
	if li := listing(); li.DoNotContactVersion != 3 || li.DoNotContactOn || li.State != platformlead.Unlisted {
		t.Errorf("after off v3 the lead = %+v, want version 3, off, still unlisted (a lift lists nothing)", li)
	}
}
