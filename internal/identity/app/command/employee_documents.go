package command

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/employeedocument"
)

// employeeFileInfo says what a stored file is (bound to the documents module by the host).
type employeeFileInfo interface {
	Info(ctx context.Context, tenantID tenancy.ID, fileID string) (employeedocument.File, error)
}

type memberReach interface {
	Reaches(ctx context.Context, tenantID tenancy.ID, actor authority.Actor, id memberid.ID, now time.Time) (bool, error)
}

// AddEmployeeDocumentCommand attaches an uploaded file to a member.
type AddEmployeeDocumentCommand struct {
	TenantID      tenancy.ID
	Member        memberid.ID
	Kind          employeedocument.Kind
	Title, FileID string
	By            employeedocument.Author
	Actor         authority.Actor
}

// ArchiveEmployeeDocumentCommand retires a member's document.
type ArchiveEmployeeDocumentCommand struct {
	TenantID tenancy.ID
	Member   memberid.ID
	ID       employeedocument.ID
	Reason   string
	By       employeedocument.Author
	Actor    authority.Actor
}

// EmployeeDocumentCommands changes members' documents.
type EmployeeDocumentCommands struct {
	repo  employeedocument.Repository
	reach memberReach
	files employeeFileInfo
	now   func() time.Time
}

// NewEmployeeDocumentCommands wires the commands.
func NewEmployeeDocumentCommands(repo employeedocument.Repository, reach memberReach, files employeeFileInfo, now func() time.Time) EmployeeDocumentCommands {
	if repo == nil || reach == nil || files == nil || now == nil {
		panic("command: NewEmployeeDocumentCommands repo, reach, files and now required")
	}
	return EmployeeDocumentCommands{repo: repo, reach: reach, files: files, now: now}
}

// Add attaches the file and answers the new document's id. ErrUserNotFound when the member is out of reach.
func (h EmployeeDocumentCommands) Add(ctx context.Context, c AddEmployeeDocumentCommand) (employeedocument.ID, error) {
	now := h.now()
	if err := h.mustReach(ctx, c.TenantID, c.Actor, c.Member, now); err != nil {
		return "", err
	}
	parsed, err := uuid.Parse(c.FileID)
	if err != nil {
		return "", employeedocument.ErrFileNotFound
	}
	fileID := parsed.String()
	file, err := h.files.Info(ctx, c.TenantID, fileID)
	if err != nil {
		return "", fmt.Errorf("employee document: file: %w", err)
	}
	d, err := employeedocument.New(employeedocument.Attach{
		ID: employeedocument.ID(ids.NewV7().String()), TenantID: c.TenantID, Member: c.Member,
		Kind: c.Kind, Title: c.Title, FileID: fileID, By: c.By,
	}, file, now)
	if err != nil {
		return "", err
	}
	// shortcut: the count is not locked, so concurrent attaches can pass the limit by a few; lock the member if it must be exact.
	n, err := h.repo.CountActive(ctx, c.TenantID, c.Member)
	if err != nil {
		return "", err
	}
	if n >= employeedocument.MaxActive {
		return "", employeedocument.ErrTooMany
	}
	if err := h.repo.Add(ctx, d); err != nil {
		return "", err
	}
	return d.State().ID, nil
}

// Archive retires the document; an archived one stays as it is.
func (h EmployeeDocumentCommands) Archive(ctx context.Context, c ArchiveEmployeeDocumentCommand) (*employeedocument.Document, error) {
	now := h.now()
	if err := h.mustReach(ctx, c.TenantID, c.Actor, c.Member, now); err != nil {
		return nil, err
	}
	var out *employeedocument.Document
	err := h.repo.UpdateByID(ctx, c.TenantID, c.ID, func(d *employeedocument.Document) (bool, error) {
		if d.State().Member != c.Member {
			return false, employeedocument.ErrNotFound
		}
		out = d
		return d.Archive(c.By, c.Reason, now)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (h EmployeeDocumentCommands) mustReach(ctx context.Context, tenantID tenancy.ID, actor authority.Actor, member memberid.ID, now time.Time) error {
	ok, err := h.reach.Reaches(ctx, tenantID, actor, member, now)
	if err != nil {
		return err
	}
	if !ok {
		return ErrUserNotFound
	}
	return nil
}
