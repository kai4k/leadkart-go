package employeedocument_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/employeedocument"
)

func TestDocument_AttachAndArchive(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	in := employeedocument.Attach{
		ID: "d1", TenantID: "t1", Member: "m1", Kind: employeedocument.KindPAN, Title: " PAN card ", FileID: "f1",
		By: employeedocument.Author{MembershipID: "m2"},
	}
	file := employeedocument.File{Purpose: employeedocument.Purpose, ContentType: "application/pdf", SizeBytes: 10, Found: true}

	if _, err := employeedocument.New(in, employeedocument.File{}, now); !errors.Is(err, employeedocument.ErrFileNotFound) {
		t.Fatalf("missing file: %v", err)
	}
	if _, err := employeedocument.New(in, employeedocument.File{Purpose: "signature", Found: true}, now); !errors.Is(err, employeedocument.ErrInvalid) {
		t.Fatalf("wrong purpose: %v", err)
	}
	long := in
	long.Title = strings.Repeat("x", 121)
	if _, err := employeedocument.New(long, file, now); !errors.Is(err, employeedocument.ErrInvalid) {
		t.Fatalf("long title: %v", err)
	}

	d, err := employeedocument.New(in, file, now)
	if err != nil || d.State().Title != "PAN card" || len(d.PullEvents()) != 1 {
		t.Fatalf("new: %v", err)
	}
	if _, err := d.Archive(in.By, "  ", now); !errors.Is(err, employeedocument.ErrInvalid) {
		t.Fatalf("archive without reason: %v", err)
	}
	if changed, err := d.Archive(in.By, "replaced", now); err != nil || !changed || d.State().ArchiveReason != "replaced" || len(d.PullEvents()) != 1 {
		t.Fatalf("archive: %v %v", changed, err)
	}
	if changed, err := d.Archive(in.By, "again", now); err != nil || changed || d.State().ArchiveReason != "replaced" {
		t.Fatalf("archive twice: %v %v", changed, err)
	}
}
