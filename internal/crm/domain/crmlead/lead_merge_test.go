package crmlead_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

func depthLead(stage crmlead.Stage, convertedAt time.Time) *crmlead.CrmLead {
	return crmlead.UnmarshalFromDB(crmlead.Snapshot{
		ID: crmlead.ID(uuid.NewString()), Stage: stage, ConvertedAt: convertedAt, ConvertedFrom: crmlead.StageContacted,
	})
}

func TestMergeInto(t *testing.T) {
	t.Parallel()
	now, by, winner := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC), uuid.NewString(), crmlead.ID(uuid.NewString())
	if err := depthLead(crmlead.StageConverted, now).MergeInto(winner, by, now); !errors.Is(err, crmlead.ErrMergeLoserConverted) {
		t.Fatalf("converted loser: %v", err)
	}
	l := depthLead(crmlead.StageContacted, time.Time{})
	if err := l.MergeInto(l.ID(), by, now); !errors.Is(err, crmlead.ErrInvalid) {
		t.Fatalf("into itself: %v", err)
	}
	if err := l.MergeInto(winner, by, now); err != nil || l.Stage() != crmlead.StageMerged || l.MergedInto() != winner {
		t.Fatalf("merge: %v %s", err, l.Stage())
	}
	if err := l.MergeInto(winner, by, now); !errors.Is(err, crmlead.ErrMerged) {
		t.Fatalf("twice: %v", err)
	}
}

func TestConversionUndo(t *testing.T) {
	t.Parallel()
	now, by := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC), uuid.NewString()
	if err := depthLead(crmlead.StageConverted, now.AddDate(0, 0, -8)).RequestConversionUndo(by, now); !errors.Is(err, crmlead.ErrConversionTooOld) {
		t.Fatalf("day 8: %v", err)
	}
	l := depthLead(crmlead.StageConverted, now.AddDate(0, 0, -7))
	if got := l.ConversionUndoUntil(); got.Format(time.DateOnly) != "2026-12-20" {
		t.Fatalf("until = %s", got)
	}
	if l.CompleteConversionUndo(by, now) {
		t.Fatal("completed an undo nobody asked for")
	}
	if err := l.RequestConversionUndo(by, now); err != nil {
		t.Fatalf("day 7: %v", err)
	}
	if !l.ConversionUndoUntil().IsZero() {
		t.Fatal("a pending undo is still offered")
	}
	if err := l.RequestConversionUndo(by, now); !errors.Is(err, crmlead.ErrConversionUndoPending) {
		t.Fatalf("twice: %v", err)
	}
	if !l.CompleteConversionUndo(by, now) || l.Stage() != crmlead.StageContacted || !l.ConvertedAt().IsZero() {
		t.Fatalf("complete: %s", l.Stage())
	}
}
