package leadnote_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadnote"
)

const (
	noteID   = "01923400-0000-7000-8000-ffffffff0001"
	tenantID = "01923400-0000-7000-8000-bbbbbbbb0001"
	leadID   = "01923400-0000-7000-8000-aaaaaaaa0001"
	memberID = "01923400-0000-7000-8000-cccccccc0001"
	importID = "01923400-0000-7000-8000-dddddddd0001"
)

var at = time.Date(2026, 12, 25, 9, 30, 0, 0, time.UTC)

func TestNew_CarriesTheNoteAndRaisesOneEvent(t *testing.T) {
	t.Parallel()
	n, err := leadnote.New(leadnote.ID(noteID), tenancy.ID(tenantID), crmlead.ID(leadID), "  called, wants the price list  ", memberID, at)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if n.Body() != "called, wants the price list" || n.LeadID() != crmlead.ID(leadID) || n.CreatedByMembershipID() != memberID || !n.CreatedAt().Equal(at) {
		t.Fatalf("fields: %+v", n)
	}
	if n.ImportID() != "" || n.SourceKey() != "" {
		t.Fatalf("a typed note has no import: %q %q", n.ImportID(), n.SourceKey())
	}
	evs := n.PullEvents()
	ev, ok := evs[0].(leadnote.AddedEvent)
	if len(evs) != 1 || !ok || ev.NoteID != n.ID() || ev.LeadID != n.LeadID() || ev.By != memberID || !ev.At.Equal(at) {
		t.Fatalf("events = %+v", evs)
	}
	if again := n.PullEvents(); len(again) != 0 {
		t.Fatalf("events are drained once, got %d more", len(again))
	}
}

func TestNew_Refusals(t *testing.T) {
	t.Parallel()
	ok := func() (leadnote.ID, tenancy.ID, crmlead.ID, string, string) {
		return leadnote.ID(noteID), tenancy.ID(tenantID), crmlead.ID(leadID), "text", memberID
	}
	for name, mutate := range map[string]func(*leadnote.ID, *tenancy.ID, *crmlead.ID, *string, *string){
		"no id":            func(i *leadnote.ID, _ *tenancy.ID, _ *crmlead.ID, _, _ *string) { *i = "" },
		"no tenant":        func(_ *leadnote.ID, ti *tenancy.ID, _ *crmlead.ID, _, _ *string) { *ti = "" },
		"no lead":          func(_ *leadnote.ID, _ *tenancy.ID, l *crmlead.ID, _, _ *string) { *l = "" },
		"an empty body":    func(_ *leadnote.ID, _ *tenancy.ID, _ *crmlead.ID, b, _ *string) { *b = "" },
		"a blank body":     func(_ *leadnote.ID, _ *tenancy.ID, _ *crmlead.ID, b, _ *string) { *b = " \n\t " },
		"a body of 2001":   func(_ *leadnote.ID, _ *tenancy.ID, _ *crmlead.ID, b, _ *string) { *b = strings.Repeat("a", 2001) },
		"a NUL in a body":  func(_ *leadnote.ID, _ *tenancy.ID, _ *crmlead.ID, b, _ *string) { *b = "a\x00b" },
		"no author":        func(_ *leadnote.ID, _ *tenancy.ID, _ *crmlead.ID, _, by *string) { *by = "" },
		"an author no uid": func(_ *leadnote.ID, _ *tenancy.ID, _ *crmlead.ID, _, by *string) { *by = "nobody" },
	} {
		id, ti, l, b, by := ok()
		mutate(&id, &ti, &l, &b, &by)
		if _, err := leadnote.New(id, ti, l, b, by, at); !errors.Is(err, leadnote.ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	if _, err := leadnote.New(leadnote.ID(noteID), tenancy.ID(tenantID), crmlead.ID(leadID), strings.Repeat("a", 2000), memberID, at); err != nil {
		t.Errorf("a body of exactly 2000: %v", err)
	}
	if _, err := leadnote.New(leadnote.ID(noteID), tenancy.ID(tenantID), crmlead.ID(leadID), "x", memberID, time.Time{}); !errors.Is(err, leadnote.ErrInvalid) {
		t.Errorf("no time: %v", err)
	}
}

func TestNewImported_KeepsItsSourceAndTheAuthorsName(t *testing.T) {
	t.Parallel()
	n, err := leadnote.NewImported(leadnote.ID(noteID), tenancy.ID(tenantID), crmlead.ID(leadID), "from the workbook", memberID, "Asha Rao", importID, "L-17", at)
	if err != nil {
		t.Fatalf("NewImported: %v", err)
	}
	if n.ImportID() != importID || n.SourceKey() != "L-17" || n.ByName() != "Asha Rao" {
		t.Fatalf("import fields: %q %q %q", n.ImportID(), n.SourceKey(), n.ByName())
	}
	for name, c := range map[string]struct{ importID, key string }{
		"no import id":    {"", "L-17"},
		"no source key":   {importID, ""},
		"a bad import id": {"x", "L-17"},
	} {
		if _, err := leadnote.NewImported(leadnote.ID(noteID), tenancy.ID(tenantID), crmlead.ID(leadID), "b", memberID, "", c.importID, c.key, at); !errors.Is(err, leadnote.ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
}

// A note is never edited or removed: the type has no method that changes it, whatever the future adds.
func TestLeadNote_NeverEdited(t *testing.T) {
	t.Parallel()
	allowed := map[string]bool{"PullEvents": true}
	typ := reflect.TypeFor[*leadnote.LeadNote]()
	for m := range typ.Methods() {
		name := m.Name
		if allowed[name] {
			continue
		}
		for _, verb := range []string{"Set", "Edit", "Update", "Change", "Delete", "Remove", "Amend", "Replace", "Append", "Rewrite"} {
			if strings.HasPrefix(name, verb) {
				t.Errorf("LeadNote.%s changes a note; notes are append-only", name)
			}
		}
	}
	repo := reflect.TypeFor[leadnote.Repository]()
	for m := range repo.Methods() {
		if !strings.HasPrefix(m.Name, "Add") && !strings.HasPrefix(m.Name, "List") && !strings.HasPrefix(m.Name, "Get") {
			t.Errorf("Repository.%s: a note repository only adds and reads", m.Name)
		}
	}
}
