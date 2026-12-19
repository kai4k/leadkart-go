package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/documentsettings"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// The purposes a stored image must have to be printed as the logo or the signature.
const (
	purposeLogo      = "letterhead_logo"
	purposeSignature = "signature"
)

// FileInfoReader answers what a stored file is. The files belong to the documents module, so the
// composition root binds it.
type FileInfoReader interface {
	// FileInfo returns the purpose of the company's file; found is false when it has none with that id.
	FileInfo(ctx context.Context, tenantID tenant.ID, id string) (purpose string, found bool, err error)
}

// SaveDocumentSettingsCommand replaces what the company prints (company_settings.manage).
type SaveDocumentSettingsCommand struct {
	TenantID        tenant.ID
	Fields          documentsettings.Fields
	ExpectedVersion int64
	By              documentsettings.Author
}

// SaveDocumentSettingsHandler saves the document settings.
type SaveDocumentSettingsHandler struct {
	settings documentsettings.Repository
	accounts bankaccount.Repository
	files    FileInfoReader
	now      func() time.Time
}

// NewSaveDocumentSettingsHandler wires the handler.
func NewSaveDocumentSettingsHandler(settings documentsettings.Repository, accounts bankaccount.Repository, files FileInfoReader, now func() time.Time) SaveDocumentSettingsHandler {
	if settings == nil || accounts == nil || files == nil {
		panic("command: NewSaveDocumentSettingsHandler settings, accounts and files required")
	}
	if now == nil {
		panic("command: NewSaveDocumentSettingsHandler now required")
	}
	return SaveDocumentSettingsHandler{settings: settings, accounts: accounts, files: files, now: now}
}

// Handle stores the settings. [documentsettings.ErrInvalid] (naming the field) and
// [documentsettings.ErrVersionConflict] are the caller's answers.
func (h SaveDocumentSettingsHandler) Handle(ctx context.Context, cmd SaveDocumentSettingsCommand) error {
	f, err := cmd.Fields.Clean()
	if err != nil {
		return fmt.Errorf("save document settings: %w", err)
	}
	if err := h.checkImage(ctx, cmd.TenantID, "logo_file_id", f.LogoFileID, purposeLogo); err != nil {
		return fmt.Errorf("save document settings: %w", err)
	}
	if err := h.checkImage(ctx, cmd.TenantID, "signature_file_id", f.SignatureFileID, purposeSignature); err != nil {
		return fmt.Errorf("save document settings: %w", err)
	}
	if err := h.checkAccount(ctx, cmd.TenantID, bankaccount.ID(f.PrintBankAccountID)); err != nil {
		return fmt.Errorf("save document settings: %w", err)
	}
	err = h.settings.UpdateByID(ctx, cmd.TenantID, func(s *documentsettings.Settings) (bool, error) {
		if err := s.Replace(f, cmd.ExpectedVersion, cmd.By, h.now().UTC()); err != nil {
			return false, err
		}
		return true, nil
	})
	if err != nil {
		return fmt.Errorf("save document settings: %w", err)
	}
	return nil
}

func (h SaveDocumentSettingsHandler) checkImage(ctx context.Context, tenantID tenant.ID, field, id, purpose string) error {
	if id == "" {
		return nil
	}
	got, found, err := h.files.FileInfo(ctx, tenantID, id)
	switch {
	case err != nil:
		return err
	case !found:
		return refusedField(field, "not_found")
	case got != purpose:
		return refusedField(field, "wrong_purpose")
	}
	return nil
}

func (h SaveDocumentSettingsHandler) checkAccount(ctx context.Context, tenantID tenant.ID, id bankaccount.ID) error {
	if id == "" {
		return nil
	}
	a, err := h.accounts.GetByID(ctx, tenantID, id)
	switch {
	case errors.Is(err, bankaccount.ErrNotFound):
		return refusedField("print_bank_account_id", "not_found")
	case err != nil:
		return err
	case !a.Active():
		return refusedField("print_bank_account_id", "inactive")
	}
	return nil
}

func refusedField(field, code string) error {
	return fieldcheck.Invalid(documentsettings.ErrInvalid, field, code, "%s: %s", field, code)
}
