package exportrequest_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/exports/domain/exportrequest"
)

var at = time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)

func pending(t *testing.T, id exportrequest.ID, query string) *exportrequest.ExportRequest {
	t.Helper()
	spec := exportrequest.Spec{Route: "POST /api/v1/things/export", Name: "things", Format: "csv", Query: query}
	r, err := exportrequest.New(id, "company", "member", spec, []byte(`{}`), at)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return r
}

func TestNew_RefusesAMissingPart(t *testing.T) {
	t.Parallel()
	_, err := exportrequest.New("id", "company", "", exportrequest.Spec{}, nil, at)
	if !errors.Is(err, exportrequest.ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
}

func TestAdmit_JoinsTheSameAskAndCapsTheRest(t *testing.T) {
	t.Parallel()
	waiting := make([]*exportrequest.ExportRequest, 0, exportrequest.MaxPending)
	for i := range exportrequest.MaxPending {
		waiting = append(waiting, pending(t, exportrequest.ID(rune('a'+i)), string(rune('a'+i))))
	}
	if got, err := exportrequest.Admit(waiting, pending(t, "new", "a")); err != nil || got != waiting[0].ID() {
		t.Errorf("same ask = %q, %v; want the pending id", got, err)
	}
	if _, err := exportrequest.Admit(waiting, pending(t, "new", "z")); !errors.Is(err, exportrequest.ErrPendingLimit) {
		t.Errorf("err = %v, want ErrPendingLimit", err)
	}
	if got, err := exportrequest.Admit(waiting[:9], pending(t, "new", "z")); err != nil || got != "" {
		t.Errorf("tenth = %q, %v; want admitted", got, err)
	}
}

func TestExportRequest_ServesTheFileOnlyWhileReadyAndFresh(t *testing.T) {
	t.Parallel()
	r := pending(t, "id", "")
	if err := r.Downloadable(at); !errors.Is(err, exportrequest.ErrNotReady) {
		t.Errorf("pending: %v", err)
	}
	if err := r.MarkReady("things.csv", "key", 3, at); err != nil {
		t.Fatalf("MarkReady: %v", err)
	}
	if err := r.Downloadable(at.Add(exportrequest.TTL - time.Second)); err != nil {
		t.Errorf("fresh: %v", err)
	}
	if err := r.Downloadable(at.Add(exportrequest.TTL)); !errors.Is(err, exportrequest.ErrExpired) {
		t.Errorf("old: %v", err)
	}
	if err := r.MarkFailed(at); !errors.Is(err, exportrequest.ErrNotPending) {
		t.Errorf("finished twice: %v", err)
	}
	if n := len(r.PullEvents()); n != 2 {
		t.Errorf("events = %d, want requested and ready", n)
	}
}

func TestExportRequest_VisibleToTheRequesterOnly(t *testing.T) {
	t.Parallel()
	r := pending(t, "id", "")
	if !r.VisibleTo("member") || r.VisibleTo("other") || r.VisibleTo("") {
		t.Error("only the requester may see it")
	}
}
