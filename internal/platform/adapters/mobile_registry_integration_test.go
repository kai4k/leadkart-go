//go:build integration

// arch-test:no-timeout-needed — per-test clone database + pgxpool conn
//   timeouts + package-level `task ci:test:int -timeout=15m` already bound
//   execution.

package adapters_test

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

const contactHangGuard = 30 * time.Second

// mobileSeq numbers the mobiles uniqueMobile hands out; the package shares one database, so a number a test creates a contact on
// must be its own whatever order -shuffle runs the tests in.
var mobileSeq atomic.Uint64

// uniqueMobile returns an E.164 mobile no other test in this run has used (the +91981200000 range, apart from the fixed numbers).
func uniqueMobile() string { return fmt.Sprintf("+91981%07d", 2000000+mobileSeq.Add(1)) }

func contactForm(t *testing.T, name, mobile string) leadform.Form {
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

type supplyRig struct {
	tx       *pg.Transactor
	contacts *adapters.UnverifiedContactRepository
	mobiles  *adapters.MobileRegistry
	numbers  *adapters.DoNotContactRepository
	reader   *adapters.UnverifiedContactReader
	create   command.CreateUnverifiedContactHandler
	edit     command.EditUnverifiedContactHandler
}

func newSupplyRig(t *testing.T) supplyRig {
	t.Helper()
	pool := platformPool(t)
	tx := pg.NewTransactor(pool)
	contacts := adapters.NewUnverifiedContactRepository(pool, tx)
	mobiles := adapters.NewMobileRegistry(pool)
	return supplyRig{
		tx: tx, contacts: contacts, mobiles: mobiles, numbers: adapters.NewDoNotContactRepository(pool, tx), reader: adapters.NewUnverifiedContactReader(pool, tx),
		create: command.NewCreateUnverifiedContactHandler(tx, contacts, mobiles, nowUTC, func() unverifiedcontact.ID { return unverifiedcontact.ID(ids.NewV7().String()) }),
		edit:   command.NewEditUnverifiedContactHandler(tx, contacts, mobiles, nowUTC),
	}
}

func (r supplyRig) created(t *testing.T, name, mobile string) unverifiedcontact.ID {
	t.Helper()
	out, err := r.create.Handle(t.Context(), command.CreateUnverifiedContactCommand{
		Form: contactForm(t, name, mobile), CreatedBy: unverifiedcontact.MembershipID(ids.NewV7().String()),
	})
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	return out.ContactID
}

// Two creates of one number cannot both pass: the second queues on the number's lock behind the first, which holds it while it
// writes, and when the first commits the second sees the contact and is refused. Postgres reports the second waiting (by the
// holder's pid); no sleep, no deadline guess.
func TestMobileClaim_TwoCreatesOfOneNumberCannotBothPass(t *testing.T) {
	t.Parallel()
	rig := newSupplyRig(t)
	const mobile = "+919811100001"
	agent := unverifiedcontact.MembershipID(ids.NewV7().String())

	second := make(chan error, 1)
	secondDone := make(chan struct{})
	err := rig.tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
		if holder, _, err := rig.mobiles.Claim(ctx, mobile, ""); err != nil || holder != nil {
			return fmt.Errorf("the first claim held by %v: want the number free: %w", holder, err)
		}
		holderTx, _ := pg.TxFromContext(ctx)
		go func() {
			defer close(secondDone)
			cctx, cancel := context.WithTimeout(t.Context(), contactHangGuard)
			defer cancel()
			_, err := rig.create.Handle(cctx, command.CreateUnverifiedContactCommand{Form: contactForm(t, "Second", mobile), CreatedBy: agent})
			second <- err
		}()
		if err := pgtest.RequireQueued(t.Context(), sharedPG.OwnerDSN(t), "%platform.mobile:%", holderTx.Conn().PgConn().PID(), secondDone); err != nil {
			return fmt.Errorf("the second create must queue behind the first's claim: %w", err)
		}
		c, err := unverifiedcontact.New(unverifiedcontact.ID(ids.NewV7().String()), contactForm(t, "First", mobile), agent, nowUTC())
		if err != nil {
			return err
		}
		return rig.contacts.Add(ctx, c)
	})
	if err != nil {
		t.Fatalf("holder: %v", err)
	}
	var dup *unverifiedcontact.DuplicateError
	if got := <-second; !errors.As(got, &dup) || dup.Holder.Kind != unverifiedcontact.HolderContact {
		t.Fatalf("the second create = %v, want a duplicate held by the first contact", got)
	}
	gotScan, err := rig.reader.ListContacts(t.Context(), query.ContactSortOldest, query.ContactFilter{QMobile: mobile, NowAt: nowUTC()}, emptyCursor, 10)
	got := gotScan.Rows
	if err != nil || len(got) != 1 {
		t.Fatalf("contacts holding the number = %d, %v; want exactly 1", len(got), err)
	}
}

// Two edits onto one free number cannot both pass either.
func TestMobileClaim_TwoEditsOntoOneNumberCannotBothPass(t *testing.T) {
	t.Parallel()
	rig := newSupplyRig(t)
	const target = "+919811100004"
	a := rig.created(t, "Alpha Pharma", "+919811100002")
	b := rig.created(t, "Beta Pharma", "+919811100003")
	agent := unverifiedcontact.MembershipID(ids.NewV7().String())

	second := make(chan error, 1)
	secondDone := make(chan struct{})
	err := rig.tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
		// the first edit, as the handler runs it, held open: claim the number, then change the contact
		if holder, _, err := rig.mobiles.Claim(ctx, target, a); err != nil || holder != nil {
			return fmt.Errorf("the first claim held by %v: want the number free: %w", holder, err)
		}
		holderTx, _ := pg.TxFromContext(ctx)
		go func() {
			defer close(secondDone)
			cctx, cancel := context.WithTimeout(t.Context(), contactHangGuard)
			defer cancel()
			second <- rig.edit.Handle(cctx, command.EditUnverifiedContactCommand{ContactID: b, Form: contactForm(t, "Beta Pharma", target), EditedBy: agent})
		}()
		if err := pgtest.RequireQueued(t.Context(), sharedPG.OwnerDSN(t), "%platform.mobile:%", holderTx.Conn().PgConn().PID(), secondDone); err != nil {
			return fmt.Errorf("the second edit must queue behind the first's claim: %w", err)
		}
		return rig.contacts.UpdateByID(ctx, a, func(c *unverifiedcontact.UnverifiedContact) (bool, error) {
			_, err := c.Edit(contactForm(t, "Alpha Pharma", target), agent, nowUTC())
			return err == nil, err
		})
	})
	if err != nil {
		t.Fatalf("holder: %v", err)
	}
	var dup *unverifiedcontact.DuplicateError
	if got := <-second; !errors.As(got, &dup) || dup.Holder.ID != a.String() {
		t.Fatalf("the second edit = %v, want a duplicate held by A", got)
	}
}

// The claim answers what holds a number, a rejected contact only as a warning, and never the contact itself.
func TestMobileClaim_AnswersTheHolderAndTheRejectedWarning(t *testing.T) {
	t.Parallel()
	rig := newSupplyRig(t)
	live := rig.created(t, "Live", "+919811100010")
	rejected := rig.created(t, "Rejected", "+919811100011")
	if err := command.NewRejectUnverifiedContactHandler(rig.contacts, nowUTC).Handle(t.Context(), command.RejectUnverifiedContactCommand{
		ContactID: rejected, ReasonCode: unverifiedcontact.ReasonOther, Reason: "wrong number", RejectedBy: unverifiedcontact.MembershipID(ids.NewV7().String()),
	}); err != nil {
		t.Fatal(err)
	}
	claim := func(mobile string, except unverifiedcontact.ID) (*unverifiedcontact.Holder, bool) {
		t.Helper()
		var h *unverifiedcontact.Holder
		var warned bool
		err := rig.tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) (err error) {
			h, warned, err = rig.mobiles.Claim(ctx, mobile, except)
			return err
		})
		if err != nil {
			t.Fatalf("claim %s: %v", mobile, err)
		}
		return h, warned
	}
	if h, _ := claim("+919811100010", ""); h == nil || h.Kind != unverifiedcontact.HolderContact || h.ID != live.String() || h.State != "new" {
		t.Errorf("the live number's holder = %+v, want the live contact, new", h)
	}
	if h, _ := claim("+919811100010", live); h != nil {
		t.Errorf("the contact's own number is held by %+v, want it free for the contact itself", h)
	}
	if h, warned := claim("+919811100011", ""); h != nil || !warned {
		t.Errorf("a rejected contact's number = %+v, warned=%v; want free with the warning", h, warned)
	}
	if h, warned := claim("+919811100099", ""); h != nil || warned {
		t.Errorf("an unknown number = %+v, warned=%v; want free", h, warned)
	}
	if _, _, err := rig.mobiles.Claim(t.Context(), "+919811100010", ""); err == nil {
		t.Error("a claim outside a transaction succeeded: its lock would release at once and guard nothing")
	}
}

// The mark and an edit persist and come back through the reader, with the other holders of the number and the calls.
func TestSupplyContact_DoNotContactAndEditPersist(t *testing.T) {
	t.Parallel()
	rig := newSupplyRig(t)
	id := rig.created(t, "Before", "+919811100020")
	other := rig.created(t, "Other", "+919811100021")
	agent := unverifiedcontact.MembershipID(ids.NewV7().String())

	if err := rig.edit.Handle(t.Context(), command.EditUnverifiedContactCommand{ContactID: id, Form: contactForm(t, "After", "+919811100022"), EditedBy: agent}); err != nil {
		t.Fatalf("edit: %v", err)
	}
	if err := rig.setMark().Handle(t.Context(), command.SetDoNotContactCommand{ContactID: id, On: true, Reason: "asked us to stop", By: agent}); err != nil {
		t.Fatalf("mark: %v", err)
	}
	d, err := rig.reader.GetContact(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if d.ContactName != "After" || d.MobileE164 != "+919811100022" || !d.DoNotContact || d.DoNotContactMark.Reason != "asked us to stop" || d.DoNotContactMark.SetByID != agent.String() {
		t.Errorf("detail = %+v, want the edit and the mark stored", d)
	}
	if err := rig.contacts.UpdateByID(t.Context(), id, func(c *unverifiedcontact.UnverifiedContact) (bool, error) {
		return true, c.StartCall(nowUTC())
	}); !errors.Is(err, unverifiedcontact.ErrDoNotContact) {
		t.Errorf("a call on a marked contact = %v, want ErrDoNotContact", err)
	}
	// the other holders of a number: move "other" onto the first's number via the owner path is not allowed (duplicate), so the
	// detail of "other" lists no holder
	if o, err := rig.reader.GetContact(t.Context(), other); err != nil || len(o.Duplicates) != 0 || o.DoNotContact {
		t.Errorf("other's detail = %+v, %v; want no duplicate and no mark", o, err)
	}
	if _, err := rig.reader.GetContact(t.Context(), unverifiedcontact.ID(ids.NewV7().String())); !errors.Is(err, query.ErrContactNotFound) {
		t.Errorf("an unknown contact = %v, want ErrContactNotFound", err)
	}
	if _, err := rig.reader.ListContactCalls(t.Context(), unverifiedcontact.ID(ids.NewV7().String()), query.ContactCallSortNewest, emptyCursor, 10); !errors.Is(err, query.ErrContactNotFound) {
		t.Errorf("calls of an unknown contact = %v, want ErrContactNotFound", err)
	}
}

var emptyCursor pagination.Cursor

// Do-not-contact follows the number: a number the register marks refuses every claim of it, a rejection keeps the mark, and
// lifting the mark frees the number.
func TestMobileClaim_RefusesANumberThatCarriesTheMark(t *testing.T) {
	t.Parallel()
	rig := newSupplyRig(t)
	const mobile = "+919811100030"
	agent := unverifiedcontact.MembershipID(ids.NewV7().String())
	id := rig.created(t, "Asked", mobile)
	setMark := func(on bool) {
		t.Helper()
		if err := rig.setMark().Handle(t.Context(), command.SetDoNotContactCommand{ContactID: id, On: on, Reason: "asked us", By: agent}); err != nil {
			t.Fatalf("mark %v: %v", on, err)
		}
	}
	claim := func(except unverifiedcontact.ID) (*unverifiedcontact.Holder, bool, error) {
		t.Helper()
		var h *unverifiedcontact.Holder
		var warned bool
		err := rig.tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) (err error) {
			h, warned, err = rig.mobiles.Claim(ctx, mobile, except)
			return err
		})
		return h, warned, err
	}

	setMark(true)
	if _, _, err := claim(""); !errors.Is(err, unverifiedcontact.ErrDoNotContact) {
		t.Errorf("claim while a live contact carries the mark = %v, want ErrDoNotContact", err)
	}
	if err := command.NewRejectUnverifiedContactHandler(rig.contacts, nowUTC).Handle(t.Context(), command.RejectUnverifiedContactCommand{ContactID: id, ReasonCode: unverifiedcontact.ReasonOther, Reason: "wrong number", RejectedBy: agent}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := claim(""); !errors.Is(err, unverifiedcontact.ErrDoNotContact) {
		t.Errorf("claim after the marked contact was rejected = %v, want ErrDoNotContact: the mark stays on the number", err)
	}
	// the mark belongs to the number (the register), not to a contact: no claim of it is left out, the contact's own included
	if _, _, err := claim(id); !errors.Is(err, unverifiedcontact.ErrDoNotContact) {
		t.Errorf("the marked contact's own claim = %v, want ErrDoNotContact: the mark belongs to the number", err)
	}
	setMark(false)
	if h, warned, err := claim(""); err != nil || h != nil || !warned {
		t.Errorf("claim after the lift = %+v, warned %v, %v; want free with the rejected warning", h, warned, err)
	}
}

// A verified contact holds its number (spec call 12) even when its lead is not written yet, so the window of a verify by event
// is closed; once the lead exists, the lead is the holder the answer names.
func TestMobileClaim_AVerifiedContactHoldsTheNumberBeforeItsLead(t *testing.T) {
	t.Parallel()
	rig := newSupplyRig(t)
	const mobile = "+919811100031"
	agent := unverifiedcontact.MembershipID(ids.NewV7().String())
	id := rig.created(t, "Verified Early", mobile)
	err := rig.tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
		return rig.contacts.UpdateByID(ctx, id, func(c *unverifiedcontact.UnverifiedContact) (bool, error) {
			if err := c.StartCall(nowUTC()); err != nil {
				return false, err
			}
			return true, c.MarkVerified(ids.NewV7().String(), agent, nowUTC())
		})
	})
	if err != nil {
		t.Fatalf("verify without a lead: %v", err)
	}
	var h *unverifiedcontact.Holder
	err = rig.tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) (err error) {
		h, _, err = rig.mobiles.Claim(ctx, mobile, "")
		return err
	})
	if err != nil || h == nil || h.Kind != unverifiedcontact.HolderContact || h.State != "verified" || h.ID != id.String() {
		t.Errorf("claim of a verified contact's number = %+v, %v; want the contact (verified) as holder", h, err)
	}
}

// setMark is the mark handler over the real repositories.
func (r supplyRig) setMark() command.SetDoNotContactHandler {
	return command.NewSetDoNotContactHandler(r.tx, r.contacts, r.numbers, nowUTC)
}
