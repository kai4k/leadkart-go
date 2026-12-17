package unverifiedcontact_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

const contactID = unverifiedcontact.ID("01900000-0000-7000-8000-000000000020")

func formWithName(t *testing.T, name, mobile string) leadform.Form {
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

func newContact(t *testing.T) *unverifiedcontact.UnverifiedContact {
	t.Helper()
	c, err := unverifiedcontact.New(contactID, sampleForm(t), agentID, now)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	c.PullEvents()
	return c
}

func TestEdit_OnlyOpenStates(t *testing.T) {
	t.Parallel()
	edited := formWithName(t, "Renamed Pharma", "+919876543211")

	for name, to := range map[string]func(*unverifiedcontact.UnverifiedContact) error{
		"new":     func(*unverifiedcontact.UnverifiedContact) error { return nil },
		"in_call": func(c *unverifiedcontact.UnverifiedContact) error { return c.StartCall(now) },
		"busy": func(c *unverifiedcontact.UnverifiedContact) error {
			if err := c.StartCall(now); err != nil {
				return err
			}
			return c.MarkBusy(now.Add(time.Hour), now.Add(2*time.Hour), now)
		},
	} {
		t.Run("open "+name, func(t *testing.T) {
			t.Parallel()
			c := newContact(t)
			if err := to(c); err != nil {
				t.Fatalf("move: %v", err)
			}
			c.PullEvents()
			mobile, err := c.Edit(edited, agentID, now)
			if err != nil || !mobile {
				t.Fatalf("Edit = %v, %v; want a changed mobile and no error", mobile, err)
			}
			if c.Form().ContactName() != "Renamed Pharma" {
				t.Errorf("name = %q, want the edited one", c.Form().ContactName())
			}
			if evs := c.PullEvents(); len(evs) != 1 {
				t.Errorf("events = %d, want 1 edit event", len(evs))
			}
		})
	}

	t.Run("closed rejected", func(t *testing.T) {
		t.Parallel()
		c := newContact(t)
		if err := c.StartCall(now); err != nil {
			t.Fatal(err)
		}
		if err := c.MarkRejected("not a pharma buyer", agentID, now); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Edit(edited, agentID, now); !errors.Is(err, unverifiedcontact.ErrNotEditable) {
			t.Errorf("Edit of a rejected contact = %v, want ErrNotEditable", err)
		}
	})
	t.Run("closed verified", func(t *testing.T) {
		t.Parallel()
		c := newContact(t)
		if err := c.StartCall(now); err != nil {
			t.Fatal(err)
		}
		if err := c.MarkVerified("01900000-0000-7000-8000-0000000000a1", agentID, now); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Edit(edited, agentID, now); !errors.Is(err, unverifiedcontact.ErrNotEditable) {
			t.Errorf("Edit of a verified contact = %v, want ErrNotEditable", err)
		}
	})
	t.Run("same form changes nothing", func(t *testing.T) {
		t.Parallel()
		c := newContact(t)
		if _, err := c.Edit(sampleForm(t), agentID, now); err != nil {
			t.Fatal(err)
		}
		if evs := c.PullEvents(); len(evs) != 0 {
			t.Errorf("events = %d, want none", len(evs))
		}
	})
	t.Run("same mobile is not a mobile change", func(t *testing.T) {
		t.Parallel()
		c := newContact(t)
		mobile, err := c.Edit(formWithName(t, "Renamed Pharma", "+919876543210"), agentID, now)
		if err != nil || mobile {
			t.Errorf("Edit = %v, %v; want no mobile change", mobile, err)
		}
	})
}

func TestDoNotContact_BlocksCallsAndVerify(t *testing.T) {
	t.Parallel()

	t.Run("a new contact cannot be called", func(t *testing.T) {
		t.Parallel()
		c := newContact(t)
		if err := c.ChangeDoNotContact(true, "asked us to stop", agentID, now); err != nil {
			t.Fatal(err)
		}
		if err := c.StartCall(now); !errors.Is(err, unverifiedcontact.ErrDoNotContact) {
			t.Errorf("StartCall = %v, want ErrDoNotContact", err)
		}
	})
	t.Run("an in-call contact cannot be verified or put on callback", func(t *testing.T) {
		t.Parallel()
		c := newContact(t)
		if err := c.StartCall(now); err != nil {
			t.Fatal(err)
		}
		if err := c.ChangeDoNotContact(true, "asked us to stop", agentID, now); err != nil {
			t.Fatal(err)
		}
		if err := c.MarkVerified("01900000-0000-7000-8000-0000000000a1", agentID, now); !errors.Is(err, unverifiedcontact.ErrDoNotContact) {
			t.Errorf("MarkVerified = %v, want ErrDoNotContact", err)
		}
		if err := c.MarkBusy(now.Add(time.Hour), now.Add(2*time.Hour), now); !errors.Is(err, unverifiedcontact.ErrDoNotContact) {
			t.Errorf("MarkBusy = %v, want ErrDoNotContact", err)
		}
	})
	t.Run("rejecting stays possible", func(t *testing.T) {
		t.Parallel()
		c := newContact(t)
		if err := c.StartCall(now); err != nil {
			t.Fatal(err)
		}
		if err := c.ChangeDoNotContact(true, "asked us to stop", agentID, now); err != nil {
			t.Fatal(err)
		}
		if err := c.MarkRejected("do not contact", agentID, now); err != nil {
			t.Errorf("MarkRejected = %v, want it allowed", err)
		}
	})
	t.Run("lifting the mark allows calls again and records the lead", func(t *testing.T) {
		t.Parallel()
		c := newContact(t)
		if err := c.ChangeDoNotContact(true, "asked us to stop", agentID, now); err != nil {
			t.Fatal(err)
		}
		if err := c.ChangeDoNotContact(false, "they called back", agentID, now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		if err := c.StartCall(now); err != nil {
			t.Errorf("StartCall after lifting = %v, want it allowed", err)
		}
		evs := c.PullEvents()
		if len(evs) != 3 { // set, lifted, call started
			t.Errorf("events = %d, want 3", len(evs))
		}
	})
	t.Run("setting the same mark twice records once; a reason is required", func(t *testing.T) {
		t.Parallel()
		c := newContact(t)
		if err := c.ChangeDoNotContact(true, "x", agentID, now); err != nil {
			t.Fatal(err)
		}
		if err := c.ChangeDoNotContact(true, "y", agentID, now); err != nil {
			t.Fatal(err)
		}
		if got := c.DoNotContact().Reason; got != "x" {
			t.Errorf("reason = %q, want the first one kept", got)
		}
		if err := c.ChangeDoNotContact(false, "  ", agentID, now); !errors.Is(err, unverifiedcontact.ErrInvalid) {
			t.Errorf("blank reason = %v, want ErrInvalid", err)
		}
	})
	t.Run("a verified contact's mark carries its lead", func(t *testing.T) {
		t.Parallel()
		c := newContact(t)
		if err := c.StartCall(now); err != nil {
			t.Fatal(err)
		}
		const lead = "01900000-0000-7000-8000-0000000000a1"
		if err := c.MarkVerified(lead, agentID, now); err != nil {
			t.Fatal(err)
		}
		c.PullEvents()
		if err := c.ChangeDoNotContact(true, "legal request", agentID, now); err != nil {
			t.Fatal(err)
		}
		evs := c.PullEvents()
		ev, ok := evs[0].(unverifiedcontact.DoNotContactSetEvent)
		if len(evs) != 1 || !ok || ev.PlatformLeadID != lead || !ev.On {
			t.Errorf("events = %#v, want one DoNotContactSetEvent naming the lead", evs)
		}
	})
}

func TestMarkRejected_FromNewNeedsNoCall(t *testing.T) {
	t.Parallel()
	for name, mark := range map[string]bool{"unmarked": false, "marked do not contact": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newContact(t)
			if mark {
				if err := c.ChangeDoNotContact(true, "asked us to stop", agentID, now); err != nil {
					t.Fatal(err)
				}
				c.PullEvents()
			}
			if err := c.MarkRejected("wrong number", agentID, now); err != nil {
				t.Fatalf("MarkRejected from new = %v, want it allowed", err)
			}
			evs := c.PullEvents()
			if len(evs) != 1 {
				t.Fatalf("events = %d (%v), want only the rejection: a rejection starts no call", len(evs), evs)
			}
			if _, ok := evs[0].(unverifiedcontact.RejectedEvent); !ok {
				t.Errorf("event = %T, want RejectedEvent", evs[0])
			}
			if c.DoNotContact().On != mark {
				t.Errorf("mark on = %v after the rejection, want %v: a rejection keeps the mark", c.DoNotContact().On, mark)
			}
		})
	}
}

func TestEdit_AMarkedContactKeepsItsNumber(t *testing.T) {
	t.Parallel()
	c := newContact(t)
	if err := c.ChangeDoNotContact(true, "asked us to stop", agentID, now); err != nil {
		t.Fatal(err)
	}
	c.PullEvents()
	if _, err := c.Edit(formWithName(t, "Renamed Pharma", "+919876543211"), agentID, now); !errors.Is(err, unverifiedcontact.ErrDoNotContact) {
		t.Errorf("Edit to another number = %v, want ErrDoNotContact", err)
	}
	if c.Form().MobileE164() == "+919876543211" || len(c.PullEvents()) != 0 {
		t.Error("a refused edit changed the contact or recorded an event")
	}
	same := formWithName(t, "Renamed Pharma", c.Form().MobileE164())
	if mobile, err := c.Edit(same, agentID, now); err != nil || mobile {
		t.Errorf("Edit that keeps the number = %v, %v; want it allowed", mobile, err)
	}
}
