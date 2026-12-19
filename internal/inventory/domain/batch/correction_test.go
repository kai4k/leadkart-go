package batch_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

func TestBatch_FirstReservationCommits(t *testing.T) {
	t.Parallel()
	b := stocked(t, 10)
	if !b.CommittedAt().IsZero() {
		t.Fatalf("committed by stock coming in: %v", b.CommittedAt())
	}
	for _, m := range []batch.MovementType{batch.MovementQuarantine, batch.MovementReleaseQuarantine, batch.MovementAdjustment} {
		if err := b.ApplyMovement(m, 1, fixedNow, fixedNow); err != nil {
			t.Fatalf("%s: %v", m, err)
		}
	}
	if !b.CommittedAt().IsZero() {
		t.Fatalf("committed by a movement that neither sells nor returns: %v", b.CommittedAt())
	}
	if err := b.ApplyMovement(batch.MovementReservation, 1, fixedNow, fixedNow); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	if !b.CommittedAt().Equal(fixedNow) {
		t.Fatalf("CommittedAt = %v, want %v", b.CommittedAt(), fixedNow)
	}
	later := fixedNow.Add(time.Hour)
	if err := b.ApplyMovement(batch.MovementRelease, 1, later, later); err != nil {
		t.Fatalf("release: %v", err)
	}
	if err := b.ApplyMovement(batch.MovementReservation, 1, later, later); err != nil {
		t.Fatalf("reserve again: %v", err)
	}
	if !b.CommittedAt().Equal(fixedNow) {
		t.Fatalf("CommittedAt moved to %v", b.CommittedAt())
	}

	sold := stocked(t, 10)
	if err := sold.ApplyMovement(batch.MovementOutbound, 1, fixedNow, fixedNow); err != nil {
		t.Fatalf("outbound: %v", err)
	}
	if !sold.CommittedAt().Equal(fixedNow) {
		t.Fatalf("outbound CommittedAt = %v", sold.CommittedAt())
	}
}

func TestBatch_ReturnToMakerCommits(t *testing.T) {
	t.Parallel()
	b := stocked(t, 10)
	if err := b.ApplyMovement(batch.MovementQuarantine, 2, fixedNow, fixedNow); err != nil {
		t.Fatalf("quarantine: %v", err)
	}
	if err := b.ApplyMovement(batch.MovementReturnToMaker, 2, fixedNow, fixedNow); err != nil {
		t.Fatalf("return to maker: %v", err)
	}
	if !b.CommittedAt().Equal(fixedNow) {
		t.Fatalf("CommittedAt = %v, want %v", b.CommittedAt(), fixedNow)
	}
}

func TestBatch_Correct_BeforeUseChangesOnlyNamedFields(t *testing.T) {
	t.Parallel()
	b := freshBatch(t)
	_, _, _, actor := freshIDs(t)
	number, mrp := " LOT-002 ", int64(26000)
	sameMaker := "Acme Pharma"
	exp := time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC)
	version := b.Version()

	err := b.Correct(actor, batch.Correction{
		BatchNumber: &number, MRPPaise: &mrp, ExpiryDate: &exp, ManufacturerName: &sameMaker,
	}, " typed wrong ", fixedNow)
	if err != nil {
		t.Fatalf("Correct: %v", err)
	}
	if got, _ := b.MRPPaise(); b.BatchNumber() != "LOT-002" || got != 26000 || !b.ExpiryDate().Equal(exp) {
		t.Fatalf("corrected = %q %d %v", b.BatchNumber(), got, b.ExpiryDate())
	}
	mfg, _ := farFutureDates()
	if b.ManufacturerName() != "Acme Pharma" || b.ManufacturingLicenceNumber() != "ML-12345" || !b.ManufactureDate().Equal(mfg) {
		t.Fatalf("an unnamed field changed: %q %q %v", b.ManufacturerName(), b.ManufacturingLicenceNumber(), b.ManufactureDate())
	}
	if b.Version() != version+1 || !b.CommittedAt().IsZero() {
		t.Fatalf("version %d committed %v", b.Version(), b.CommittedAt())
	}
	events := b.PullEvents()
	if len(events) != 1 {
		t.Fatalf("events = %d", len(events))
	}
	ev, ok := events[0].(batch.CorrectedEvent)
	if !ok {
		t.Fatalf("event = %T", events[0])
	}
	want := []string{batch.FieldBatchNumber, batch.FieldExpiryDate, batch.FieldMRP}
	if !slices.Equal(ev.ChangedFields, want) || ev.Reason != "typed wrong" || ev.ActorID != actor {
		t.Fatalf("event = %+v", ev)
	}
}

func TestBatch_Correct_Refusals(t *testing.T) {
	t.Parallel()
	str := func(s string) *string { return &s }
	num := func(n int64) *int64 { return &n }
	day := func(y int, m time.Month, d int) *time.Time {
		v := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
		return &v
	}
	_, _, _, actor := freshIDs(t)
	cases := []struct {
		name   string
		c      batch.Correction
		reason string
		want   error
	}{
		{"nothing named", batch.Correction{}, "why", batch.ErrNothingToCorrect},
		{"same values", batch.Correction{BatchNumber: str("LOT-001"), MRPPaise: num(25000)}, "why", batch.ErrNothingToCorrect},
		{"no reason", batch.Correction{MRPPaise: num(1)}, "  ", batch.ErrInvalid},
		{"long reason", batch.Correction{MRPPaise: num(1)}, strings.Repeat("x", 501), batch.ErrInvalid},
		{"blank number", batch.Correction{BatchNumber: str(" ")}, "why", batch.ErrInvalid},
		{"long maker", batch.Correction{ManufacturerName: str(strings.Repeat("x", 201))}, "why", batch.ErrInvalid},
		{"blank licence", batch.Correction{ManufacturingLicenceNumber: str("")}, "why", batch.ErrInvalid},
		{"negative mrp", batch.Correction{MRPPaise: num(-1)}, "why", batch.ErrInvalid},
		{"mid-month expiry", batch.Correction{ExpiryDate: day(2028, 2, 1)}, "why", batch.ErrInvalid},
		{"expiry before manufacture", batch.Correction{ExpiryDate: day(2025, 1, 31)}, "why", batch.ErrInvalid},
		{"manufacture after expiry", batch.Correction{ManufactureDate: day(2029, 1, 1)}, "why", batch.ErrInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := freshBatch(t)
			err := b.Correct(actor, tc.c, tc.reason, fixedNow)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if b.Version() != 0 || b.BatchNumber() != "LOT-001" || len(b.PullEvents()) != 0 {
				t.Fatal("a refused correction changed the batch")
			}
		})
	}
	t.Run("committed", func(t *testing.T) {
		t.Parallel()
		b := stocked(t, 10)
		if err := b.ApplyMovement(batch.MovementReservation, 1, fixedNow, fixedNow); err != nil {
			t.Fatalf("reserve: %v", err)
		}
		if err := b.Correct(actor, batch.Correction{MRPPaise: num(1)}, "why", fixedNow); !errors.Is(err, batch.ErrCommitted) {
			t.Fatalf("err = %v, want ErrCommitted", err)
		}
	})
}
