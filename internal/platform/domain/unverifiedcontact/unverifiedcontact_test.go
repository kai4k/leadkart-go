package unverifiedcontact_test

import (
	"errors"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"testing"
	"time"
)

func sampleForm(t *testing.T) leadform.Form {
	t.Helper()
	f, err := leadform.New(leadform.Input{
		ContactName:    "Test Pharma",
		MobileE164:     "+919876543210",
		Pincode:        "411001",
		City:           "Pune",
		District:       "Pune",
		State:          "Maharashtra",
		HasGst:         true,
		GstNumber:      "27AABCU9603R1ZV",
		HasPan:         true,
		PanNumber:      "AABCU9603R",
		BusinessType:   leadform.BusinessTypePCD,
		MedicineSystem: leadform.MedicineSystemAllopathic,
		OrderValue:     leadform.OrderValueUpto25000,
		BuyTimeline:    leadform.BuyTimelineWithin15Days,
	})
	if err != nil {
		t.Fatalf("sample form: %v", err)
	}
	return f
}

var (
	now     = time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	agentID = unverifiedcontact.MembershipID("01900000-0000-7000-8000-000000000001")
)

func TestNew_HappyPath(t *testing.T) {
	t.Parallel()
	c, err := unverifiedcontact.New(
		unverifiedcontact.ID("01900000-0000-7000-8000-000000000010"),
		sampleForm(t), agentID, now,
	)
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if c.State() != unverifiedcontact.StateNew {
		t.Errorf("state=%q want %q", c.State(), unverifiedcontact.StateNew)
	}
	evs := c.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("expected 1 event, got %d", len(evs))
	}
	if _, ok := evs[0].(unverifiedcontact.CreatedEvent); !ok {
		t.Errorf("expected CreatedEvent, got %T", evs[0])
	}
}

func TestNew_RejectsZeroID(t *testing.T) {
	t.Parallel()
	_, err := unverifiedcontact.New("", sampleForm(t), agentID, now)
	if !errors.Is(err, unverifiedcontact.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got %v", err)
	}
}

func TestNew_RejectsZeroAgent(t *testing.T) {
	t.Parallel()
	_, err := unverifiedcontact.New(
		unverifiedcontact.ID("01900000-0000-7000-8000-000000000010"),
		sampleForm(t), "", now,
	)
	if !errors.Is(err, unverifiedcontact.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got %v", err)
	}
}

func freshContact(t *testing.T) *unverifiedcontact.UnverifiedContact {
	t.Helper()
	c, err := unverifiedcontact.New(
		unverifiedcontact.ID("01900000-0000-7000-8000-000000000010"),
		sampleForm(t), agentID, now,
	)
	if err != nil {
		t.Fatalf("freshContact: %v", err)
	}
	_ = c.PullEvents() // drain New event
	return c
}

func TestStartCall_NewToInCall(t *testing.T) {
	t.Parallel()
	c := freshContact(t)
	if err := c.StartCall(now.Add(time.Minute)); err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if c.State() != unverifiedcontact.StateInCall {
		t.Errorf("state=%q", c.State())
	}
	evs := c.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("expected 1 event, got %d", len(evs))
	}
	if _, ok := evs[0].(unverifiedcontact.CallStartedEvent); !ok {
		t.Errorf("expected CallStartedEvent, got %T", evs[0])
	}
}

func TestStartCall_AlreadyInCall_Idempotent(t *testing.T) {
	t.Parallel()
	c := freshContact(t)
	_ = c.StartCall(now) // arch-test:ignore-err — domain test seed
	_ = c.PullEvents()
	if err := c.StartCall(now.Add(time.Minute)); err != nil {
		t.Errorf("idempotent expected, got %v", err)
	}
	if evs := c.PullEvents(); len(evs) != 0 {
		t.Errorf("expected no events on idempotent retry, got %d", len(evs))
	}
}

func TestStartCall_FromVerified_Rejected(t *testing.T) {
	t.Parallel()
	c := freshContact(t)
	_ = c.StartCall(now)                                                                      // arch-test:ignore-err — domain test seed
	_ = c.MarkVerified("01900000-0000-7000-8000-000000000020", agentID, now.Add(time.Minute)) // arch-test:ignore-err — domain test seed
	_ = c.PullEvents()
	err := c.StartCall(now.Add(2 * time.Minute))
	if !errors.Is(err, unverifiedcontact.ErrInvalid) {
		t.Errorf("expected ErrInvalid from terminal state, got %v", err)
	}
}

func TestMarkVerified_HappyPath(t *testing.T) {
	t.Parallel()
	c := freshContact(t)
	_ = c.StartCall(now) // arch-test:ignore-err — domain test seed
	_ = c.PullEvents()
	at := now.Add(2 * time.Minute)
	leadID := "01900000-0000-7000-8000-000000000020"
	if err := c.MarkVerified(leadID, agentID, at); err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if c.State() != unverifiedcontact.StateVerified {
		t.Errorf("state=%q", c.State())
	}
	if c.PlatformLeadID() != leadID {
		t.Errorf("PlatformLeadID=%q", c.PlatformLeadID())
	}
	evs := c.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("expected 1 event, got %d", len(evs))
	}
	ve, ok := evs[0].(unverifiedcontact.VerifiedEvent)
	if !ok {
		t.Fatalf("expected VerifiedEvent, got %T", evs[0])
	}
	if ve.PlatformLeadID != leadID {
		t.Errorf("event.PlatformLeadID=%q", ve.PlatformLeadID)
	}
}

func TestMarkVerified_RequiresInCallState(t *testing.T) {
	t.Parallel()
	c := freshContact(t)
	err := c.MarkVerified("01900000-0000-7000-8000-000000000020", agentID, now.Add(time.Minute)) // from New
	if !errors.Is(err, unverifiedcontact.ErrInvalid) {
		t.Errorf("expected ErrInvalid (not in_call), got %v", err)
	}
}

func TestMarkVerified_RequiresLeadID(t *testing.T) {
	t.Parallel()
	c := freshContact(t)
	_ = c.StartCall(now) // arch-test:ignore-err — domain test seed
	err := c.MarkVerified("", agentID, now.Add(time.Minute))
	if !errors.Is(err, unverifiedcontact.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got %v", err)
	}
}

func TestMarkVerified_Idempotent(t *testing.T) {
	t.Parallel()
	c := freshContact(t)
	_ = c.StartCall(now) // arch-test:ignore-err — domain test seed
	at := now.Add(2 * time.Minute)
	_ = c.MarkVerified("01900000-0000-7000-8000-000000000020", agentID, at) // arch-test:ignore-err — domain test seed
	_ = c.PullEvents()
	if err := c.MarkVerified("01900000-0000-7000-8000-000000000020", agentID, at.Add(time.Minute)); err != nil {
		t.Errorf("idempotent expected, got %v", err)
	}
	if evs := c.PullEvents(); len(evs) != 0 {
		t.Errorf("expected no events on idempotent retry, got %d", len(evs))
	}
}

func TestMarkRejected_HappyPath(t *testing.T) {
	t.Parallel()
	c := freshContact(t)
	_ = c.StartCall(now) // arch-test:ignore-err — domain test seed
	_ = c.PullEvents()
	at := now.Add(2 * time.Minute)
	if err := c.MarkRejected(unverifiedcontact.ReasonOther, "Wrong number", agentID, at); err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if c.State() != unverifiedcontact.StateRejected {
		t.Errorf("state=%q", c.State())
	}
	if c.RejectionReason() != "Wrong number" {
		t.Errorf("reason=%q", c.RejectionReason())
	}
	evs := c.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("expected 1 event, got %d", len(evs))
	}
	if _, ok := evs[0].(unverifiedcontact.RejectedEvent); !ok {
		t.Errorf("expected RejectedEvent, got %T", evs[0])
	}
}

func TestMarkRejected_RequiresReason(t *testing.T) {
	t.Parallel()
	c := freshContact(t)
	_ = c.StartCall(now) // arch-test:ignore-err — domain test seed
	err := c.MarkRejected(unverifiedcontact.ReasonOther, "   ", agentID, now.Add(time.Minute))
	if !errors.Is(err, unverifiedcontact.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got %v", err)
	}
}

func TestMarkBusy_HappyPath(t *testing.T) {
	t.Parallel()
	c := freshContact(t)
	_ = c.StartCall(now) // arch-test:ignore-err — domain test seed
	_ = c.PullEvents()
	cbAt := now.Add(time.Hour)
	cbEnd := cbAt.Add(30 * time.Minute)
	if err := c.MarkBusy(cbAt, cbEnd, now); err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if c.State() != unverifiedcontact.StateBusy {
		t.Errorf("state=%q", c.State())
	}
	if !c.BusyCallbackAt().Equal(cbAt) {
		t.Errorf("BusyCallbackAt=%v want %v", c.BusyCallbackAt(), cbAt)
	}
}

func TestMarkBusy_RejectsPastCallback(t *testing.T) {
	t.Parallel()
	c := freshContact(t)
	_ = c.StartCall(now) // arch-test:ignore-err — domain test seed
	err := c.MarkBusy(now.Add(-time.Hour), now.Add(-30*time.Minute), now)
	if !errors.Is(err, unverifiedcontact.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got %v", err)
	}
}

func TestMarkBusy_RejectsEndBeforeStart(t *testing.T) {
	t.Parallel()
	c := freshContact(t)
	_ = c.StartCall(now) // arch-test:ignore-err — domain test seed
	err := c.MarkBusy(now.Add(time.Hour), now.Add(time.Minute), now)
	if !errors.Is(err, unverifiedcontact.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got %v", err)
	}
}

func TestStartCall_FromBusy_ReentersInCall(t *testing.T) {
	t.Parallel()
	c := freshContact(t)
	_ = c.StartCall(now)                                          // arch-test:ignore-err — domain test seed
	_ = c.MarkBusy(now.Add(time.Hour), now.Add(2*time.Hour), now) // arch-test:ignore-err — domain test seed
	_ = c.PullEvents()
	if err := c.StartCall(now.Add(time.Hour + time.Minute)); err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if c.State() != unverifiedcontact.StateInCall {
		t.Errorf("state=%q", c.State())
	}
	if !c.BusyCallbackAt().IsZero() {
		t.Errorf("expected callback cleared on retry, got %v", c.BusyCallbackAt())
	}
}

func TestUnmarshalFromDB_RoundTrip(t *testing.T) {
	t.Parallel()
	snap := unverifiedcontact.Snapshot{
		ID:                     unverifiedcontact.ID("01900000-0000-7000-8000-000000000010"),
		Form:                   sampleForm(t),
		State:                  unverifiedcontact.StateVerified,
		PlatformLeadID:         "01900000-0000-7000-8000-000000000020",
		CreatedAt:              now,
		CreatedByMembershipID:  agentID,
		VerifiedAt:             now.Add(time.Minute),
		VerifiedByMembershipID: agentID,
	}
	c := unverifiedcontact.UnmarshalFromDB(snap)
	if c.State() != unverifiedcontact.StateVerified {
		t.Errorf("state=%q", c.State())
	}
	if c.PlatformLeadID() != snap.PlatformLeadID {
		t.Errorf("PlatformLeadID round-trip failed")
	}
}

// A rejection names its reason from a closed set beside the free text.
func TestMarkRejected_ReasonCodeClosedSet(t *testing.T) {
	t.Parallel()
	for _, code := range unverifiedcontact.ReasonCodes() {
		c := freshContact(t)
		_ = c.StartCall(now) // arch-test:ignore-err — domain test seed
		if err := c.MarkRejected(code, "no reason typed", agentID, now.Add(time.Minute)); err != nil {
			t.Errorf("code %q refused: %v", code, err)
			continue
		}
		if c.RejectionReasonCode() != code {
			t.Errorf("code = %q, want %q", c.RejectionReasonCode(), code)
		}
	}
	for _, code := range []unverifiedcontact.ReasonCode{"", "bad", "OTHER"} {
		c := freshContact(t)
		_ = c.StartCall(now) // arch-test:ignore-err — domain test seed
		if err := c.MarkRejected(code, "x", agentID, now.Add(time.Minute)); !errors.Is(err, unverifiedcontact.ErrInvalid) {
			t.Errorf("code %q: %v, want ErrInvalid", code, err)
		}
	}
}

func TestNewInUpload_CarriesTheUpload(t *testing.T) {
	t.Parallel()
	const upload = "01900000-0000-7000-8000-0000000000aa"
	c, err := unverifiedcontact.NewInUpload("01900000-0000-7000-8000-0000000000bb", sampleForm(t), agentID, upload, now)
	if err != nil {
		t.Fatal(err)
	}
	if c.UploadID() != upload || c.State() != unverifiedcontact.StateNew {
		t.Errorf("upload %q state %q, want %q new", c.UploadID(), c.State(), upload)
	}
	if got := len(c.PullEvents()); got != 1 {
		t.Errorf("events = %d, want the one created event", got)
	}
	if _, err := unverifiedcontact.NewInUpload("01900000-0000-7000-8000-0000000000bb", sampleForm(t), agentID, "not-a-uuid", now); !errors.Is(err, unverifiedcontact.ErrInvalid) {
		t.Errorf("a bad upload id = %v, want ErrInvalid", err)
	}
}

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
		if err := c.MarkRejected(unverifiedcontact.ReasonOther, "not a pharma buyer", agentID, now); err != nil {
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

// markedContact is a contact whose number carries the mark in the register: the repository shows it to the contact when it loads.
func markedContact(t *testing.T) *unverifiedcontact.UnverifiedContact {
	t.Helper()
	c := newContact(t)
	c.SeeDoNotContact(unverifiedcontact.DoNotContact{On: true, Reason: "asked us to stop", SetAt: now, SetBy: agentID, Version: 1})
	return c
}

func TestDoNotContact_BlocksCallsAndVerify(t *testing.T) {
	t.Parallel()

	t.Run("a new contact cannot be called", func(t *testing.T) {
		t.Parallel()
		c := markedContact(t)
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
		c.SeeDoNotContact(unverifiedcontact.DoNotContact{On: true, Reason: "asked us to stop", SetAt: now, SetBy: agentID, Version: 1})
		if err := c.MarkVerified("01900000-0000-7000-8000-0000000000a1", agentID, now); !errors.Is(err, unverifiedcontact.ErrDoNotContact) {
			t.Errorf("MarkVerified = %v, want ErrDoNotContact", err)
		}
		if err := c.MarkBusy(now.Add(time.Hour), now.Add(2*time.Hour), now); !errors.Is(err, unverifiedcontact.ErrDoNotContact) {
			t.Errorf("MarkBusy = %v, want ErrDoNotContact", err)
		}
	})
	t.Run("a call is refused in any state while the number carries the mark", func(t *testing.T) {
		t.Parallel()
		c := markedContact(t)
		if err := c.RefuseCall(); !errors.Is(err, unverifiedcontact.ErrDoNotContact) {
			t.Errorf("RefuseCall = %v, want ErrDoNotContact", err)
		}
	})
	t.Run("rejecting stays possible", func(t *testing.T) {
		t.Parallel()
		c := newContact(t)
		if err := c.StartCall(now); err != nil {
			t.Fatal(err)
		}
		c.SeeDoNotContact(unverifiedcontact.DoNotContact{On: true, Reason: "asked us to stop", SetAt: now, SetBy: agentID, Version: 1})
		if err := c.MarkRejected(unverifiedcontact.ReasonOther, "do not contact", agentID, now); err != nil {
			t.Errorf("MarkRejected = %v, want it allowed", err)
		}
	})
	t.Run("once the mark is off the contact can be called again", func(t *testing.T) {
		t.Parallel()
		c := markedContact(t)
		c.SeeDoNotContact(unverifiedcontact.DoNotContact{On: false, Reason: "they called back", SetAt: now, SetBy: agentID, Version: 2})
		if err := c.StartCall(now); err != nil {
			t.Errorf("StartCall after lifting = %v, want it allowed", err)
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
				c = markedContact(t)
			}
			if err := c.MarkRejected(unverifiedcontact.ReasonOther, "wrong number", agentID, now); err != nil {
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
	c := markedContact(t)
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
