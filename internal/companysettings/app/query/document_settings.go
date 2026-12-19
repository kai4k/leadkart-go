package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/documentsettings"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// PrintBankView is the bank account the settings name, as a person sees it.
type PrintBankView struct {
	ID                  string
	Label               string
	Bank                string
	Branch              string
	IFSC                string
	AccountNumberMasked string
}

// DocumentSettingsView is the read model of the document settings.
type DocumentSettingsView struct {
	Fields    documentsettings.Fields
	Version   int64
	PrintBank *PrintBankView // nil when the settings name no account
}

// GetDocumentSettingsQuery selects a company's settings.
type GetDocumentSettingsQuery struct {
	TenantID tenant.ID
}

// GetDocumentSettingsHandler reads the document settings for the settings screen.
type GetDocumentSettingsHandler struct {
	settings DocumentSettingsLoader
	accounts BankAccountLoader
}

// NewGetDocumentSettingsHandler wires the handler.
func NewGetDocumentSettingsHandler(settings DocumentSettingsLoader, accounts BankAccountLoader) GetDocumentSettingsHandler {
	if settings == nil || accounts == nil {
		panic("query: NewGetDocumentSettingsHandler settings and accounts required")
	}
	return GetDocumentSettingsHandler{settings: settings, accounts: accounts}
}

// Handle returns the stored settings, or the defaults at version 0.
func (h GetDocumentSettingsHandler) Handle(ctx context.Context, q GetDocumentSettingsQuery) (DocumentSettingsView, error) {
	s, err := h.settings.GetByID(ctx, q.TenantID)
	if err != nil {
		return DocumentSettingsView{}, fmt.Errorf("get document settings: %w", err)
	}
	view := DocumentSettingsView{Fields: s.Fields(), Version: s.Version()}
	a, err := printAccount(ctx, h.accounts, q.TenantID, view.Fields.PrintBankAccountID)
	if err != nil {
		return DocumentSettingsView{}, fmt.Errorf("get document settings: %w", err)
	}
	if a != nil {
		f := a.Fields()
		view.PrintBank = &PrintBankView{
			ID: a.ID().String(), Label: a.Label(), Bank: f.Bank, Branch: f.Branch, IFSC: f.IFSC,
			AccountNumberMasked: bankaccount.MaskedNumber(f.AccountNumber),
		}
	}
	return view, nil
}

// printAccount is the account id names, nil when it names none.
func printAccount(ctx context.Context, accounts BankAccountLoader, tenantID tenant.ID, id string) (*bankaccount.Account, error) {
	if id == "" {
		return nil, nil //nolint:nilnil // no account named is not an error
	}
	a, err := accounts.GetByID(ctx, tenantID, bankaccount.ID(id))
	if errors.Is(err, bankaccount.ErrNotFound) {
		return nil, nil //nolint:nilnil // nothing to print
	}
	return a, err
}

// BankLines is the account money is paid to, as a printed document carries it.
type BankLines struct {
	Name          string
	Bank          string
	Branch        string
	IFSC          string
	AccountNumber string // in full: it is printed for the payer
}

// PrintSettingsView is what another module puts on a document.
type PrintSettingsView struct {
	Fields documentsettings.Fields
	Bank   *BankLines // nil when no account is named or it is inactive
}

// PrintSettingsQuery selects a company's print settings.
type PrintSettingsQuery struct {
	TenantID tenant.ID
}

// PrintSettingsHandler reads the settings for the document renderer. It is for the server only: the
// view carries the full account number.
type PrintSettingsHandler struct {
	settings DocumentSettingsLoader
	accounts BankAccountLoader
}

// NewPrintSettingsHandler wires the handler.
func NewPrintSettingsHandler(settings DocumentSettingsLoader, accounts BankAccountLoader) PrintSettingsHandler {
	if settings == nil || accounts == nil {
		panic("query: NewPrintSettingsHandler settings and accounts required")
	}
	return PrintSettingsHandler{settings: settings, accounts: accounts}
}

// Handle returns what to print.
func (h PrintSettingsHandler) Handle(ctx context.Context, q PrintSettingsQuery) (PrintSettingsView, error) {
	s, err := h.settings.GetByID(ctx, q.TenantID)
	if err != nil {
		return PrintSettingsView{}, fmt.Errorf("print settings: %w", err)
	}
	view := PrintSettingsView{Fields: s.Fields()}
	a, err := printAccount(ctx, h.accounts, q.TenantID, view.Fields.PrintBankAccountID)
	if err != nil {
		return PrintSettingsView{}, fmt.Errorf("print settings: %w", err)
	}
	if a != nil && a.Active() {
		f := a.Fields()
		view.Bank = &BankLines{Name: f.Name, Bank: f.Bank, Branch: f.Branch, IFSC: f.IFSC, AccountNumber: f.AccountNumber}
	}
	return view, nil
}

// CopyLabelsQuery asks the labels of a document kind's copies.
type CopyLabelsQuery struct {
	TenantID tenant.ID
	Kind     string
}

// CopyLabelsHandler reads the company's copy labels.
type CopyLabelsHandler struct {
	settings DocumentSettingsLoader
}

// NewCopyLabelsHandler wires the handler.
func NewCopyLabelsHandler(settings DocumentSettingsLoader) CopyLabelsHandler {
	if settings == nil {
		panic("query: NewCopyLabelsHandler settings required")
	}
	return CopyLabelsHandler{settings: settings}
}

// Handle returns the labels: none for a kind that takes none.
func (h CopyLabelsHandler) Handle(ctx context.Context, q CopyLabelsQuery) ([]string, error) {
	s, err := h.settings.GetByID(ctx, q.TenantID)
	if err != nil {
		return nil, fmt.Errorf("copy labels: %w", err)
	}
	return s.CopyLabels(q.Kind), nil
}
