package crmlead_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

const testBatch = "01923400-0000-7000-8000-bbbbbbbb0001"

func TestChangeStageInBatch_TheEventNamesTheBatch(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	if err := l.ChangeStageInBatch(crmlead.StageContacted, tidMemSales, "", testBatch, fixedNow); err != nil {
		t.Fatalf("ChangeStageInBatch: %v", err)
	}
	evs := l.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("events = %d, want 1", len(evs))
	}
	if e, ok := evs[0].(crmlead.StageChangedEvent); !ok || e.BatchID != testBatch {
		t.Fatalf("event = %#v, want a StageChangedEvent with BatchID %q", evs[0], testBatch)
	}
}

func TestChangeTemperatureInBatch_TheEventNamesTheBatch(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	if err := l.ChangeTemperatureInBatch(crmlead.TemperatureHot, tidMemSales, testBatch, fixedNow); err != nil {
		t.Fatalf("ChangeTemperatureInBatch: %v", err)
	}
	evs := l.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("events = %d, want 1", len(evs))
	}
	if e, ok := evs[0].(crmlead.TemperatureChangedEvent); !ok || e.BatchID != testBatch {
		t.Fatalf("event = %#v, want a TemperatureChangedEvent with BatchID %q", evs[0], testBatch)
	}
}

func TestConvertAndLoseInBatch_TheEventsNameTheBatch(t *testing.T) {
	t.Parallel()
	l := newLead(t)
	if err := l.ConvertInBatch(tidMemSales, testBatch, fixedNow); err != nil {
		t.Fatalf("ConvertInBatch: %v", err)
	}
	if e, ok := l.PullEvents()[0].(crmlead.ConvertedEvent); !ok || e.BatchID != testBatch {
		t.Fatalf("converted event batch = %q, want %q", e.BatchID, testBatch)
	}
	m := newLead(t)
	if err := m.LoseInBatch(tidMemSales, "bought elsewhere", testBatch, fixedNow); err != nil {
		t.Fatalf("LoseInBatch: %v", err)
	}
	if e, ok := m.PullEvents()[0].(crmlead.LostEvent); !ok || e.BatchID != testBatch {
		t.Fatalf("lost event batch = %q, want %q", e.BatchID, testBatch)
	}
}
