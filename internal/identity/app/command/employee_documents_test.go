package command_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/employeedocument"
)

type documentsStub struct {
	employeedocument.Repository
	active int
	added  *employeedocument.Document
}

func (s *documentsStub) CountActive(context.Context, tenancy.ID, memberid.ID) (int, error) {
	return s.active, nil
}

func (s *documentsStub) Add(_ context.Context, d *employeedocument.Document) error {
	s.added = d
	return nil
}

type reachStub bool

func (r reachStub) Reaches(context.Context, tenancy.ID, authority.Actor, memberid.ID, time.Time) (bool, error) {
	return bool(r), nil
}

type fileStub struct{}

func (fileStub) Info(context.Context, tenancy.ID, string) (employeedocument.File, error) {
	return employeedocument.File{Purpose: employeedocument.Purpose, ContentType: "application/pdf", SizeBytes: 1, Found: true}, nil
}

func TestEmployeeDocuments_AddNeedsReachAndRoom(t *testing.T) {
	t.Parallel()
	cmd := command.AddEmployeeDocumentCommand{
		TenantID: "t1", Member: "m1", Kind: employeedocument.KindPAN, Title: "PAN",
		FileID: "0192a000-0000-7000-8000-000000000001", By: employeedocument.Author{MembershipID: "m2"},
	}
	add := func(reach reachStub, repo *documentsStub) error {
		_, err := command.NewEmployeeDocumentCommands(repo, reach, fileStub{}, time.Now).Add(t.Context(), cmd)
		return err
	}
	if err := add(false, &documentsStub{}); !errors.Is(err, command.ErrUserNotFound) {
		t.Fatalf("out of reach: %v", err)
	}
	if err := add(true, &documentsStub{active: employeedocument.MaxActive}); !errors.Is(err, employeedocument.ErrTooMany) {
		t.Fatalf("full: %v", err)
	}
	repo := &documentsStub{}
	if err := add(true, repo); err != nil || repo.added == nil {
		t.Fatalf("add: %v", err)
	}
}
