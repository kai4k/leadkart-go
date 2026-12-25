package contactperson_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/crm/domain/contactperson"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

func TestContact(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)
	for _, bad := range []contactperson.Details{{}, {Name: "A", Email: "no-at"}, {Name: "A", PhoneE164: "12345"}} {
		if _, err := contactperson.New("c", "t", crmlead.ID("l"), bad, at); err == nil {
			t.Errorf("New(%+v) accepted", bad)
		}
	}
	if _, err := contactperson.New("", "t", "l", contactperson.Details{Name: "A"}, at); !errors.Is(err, contactperson.ErrInvalid) {
		t.Errorf("no id: %v", err)
	}
	c, err := contactperson.New("c", "t", "l", contactperson.Details{Name: " Asha ", PhoneE164: "+919812345678"}, at)
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := c.Update(c.Snapshot().Details, at); err != nil || changed {
		t.Errorf("same details: changed=%v err=%v", changed, err)
	}
	if !c.Deactivate(at) || c.Deactivate(at) || c.Snapshot().Active || c.Snapshot().Details.Name != "Asha" {
		t.Errorf("after deactivate: %+v", c.Snapshot())
	}
}
