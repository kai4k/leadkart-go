package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/humantext"
	"github.com/leadkart/leadkart-go/internal/companysettings/app"
	"github.com/leadkart/leadkart-go/internal/companysettings/app/command"
	"github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/documentsettings"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// documentSettingsFields is what a company chooses to print, as both the read and the save carry it.
type documentSettingsFields struct {
	LogoFileID         string              `json:"logo_file_id"`
	SignatureFileID    string              `json:"signature_file_id"`
	Phone              string              `json:"phone"`
	Email              string              `json:"email"`
	Website            string              `json:"website"`
	SignatoryName      string              `json:"signatory_name"`
	SignatoryTitle     string              `json:"signatory_title"`
	PrintBankAccountID string              `json:"print_bank_account_id"`
	UPIID              string              `json:"upi_id"`
	ShowUPIQR          bool                `json:"show_upi_qr"`
	InvoiceTerms       string              `json:"invoice_terms"`
	Declaration        string              `json:"declaration"`
	Jurisdiction       string              `json:"jurisdiction"`
	CopyLabels         map[string][]string `json:"copy_labels"`
}

// PrintBankAccountDto is the bank account the settings name, with the number masked.
type PrintBankAccountDto struct {
	ID                  string `json:"id"`
	Label               string `json:"label"`
	Bank                string `json:"bank"`
	Branch              string `json:"branch"`
	IFSC                string `json:"ifsc"`
	AccountNumberMasked string `json:"account_number_masked"`
}

// DocumentSettingsDto is the body of GET and PUT /company/document-settings.
type DocumentSettingsDto struct {
	documentSettingsFields
	PrintBankAccount *PrintBankAccountDto `json:"print_bank_account,omitzero"`
	Version          int64                `json:"version"`
}

// SaveDocumentSettingsRequest is the body of PUT /company/document-settings: every setting, and the
// version they were read at (0 for a company that has saved none).
type SaveDocumentSettingsRequest struct {
	documentSettingsFields
	ExpectedVersion *int64 `json:"expected_version"`
}

func (f documentSettingsFields) domain() documentsettings.Fields {
	return documentsettings.Fields{
		LogoFileID: f.LogoFileID, SignatureFileID: f.SignatureFileID, Phone: f.Phone, Email: f.Email, Website: f.Website,
		SignatoryName: f.SignatoryName, SignatoryTitle: f.SignatoryTitle, PrintBankAccountID: f.PrintBankAccountID,
		UPIID: f.UPIID, ShowUPIQR: f.ShowUPIQR, InvoiceTerms: f.InvoiceTerms, Declaration: f.Declaration,
		Jurisdiction: f.Jurisdiction, CopyLabels: f.CopyLabels,
	}
}

func documentSettingsToDto(v query.DocumentSettingsView) DocumentSettingsDto {
	f := v.Fields
	out := DocumentSettingsDto{
		documentSettingsFields: documentSettingsFields{
			LogoFileID: f.LogoFileID, SignatureFileID: f.SignatureFileID, Phone: f.Phone, Email: f.Email, Website: f.Website,
			SignatoryName: f.SignatoryName, SignatoryTitle: f.SignatoryTitle, PrintBankAccountID: f.PrintBankAccountID,
			UPIID: f.UPIID, ShowUPIQR: f.ShowUPIQR, InvoiceTerms: f.InvoiceTerms, Declaration: f.Declaration,
			Jurisdiction: f.Jurisdiction, CopyLabels: f.CopyLabels,
		},
		Version: v.Version,
	}
	if b := v.PrintBank; b != nil {
		out.PrintBankAccount = &PrintBankAccountDto{
			ID: b.ID, Label: b.Label, Bank: b.Bank, Branch: b.Branch, IFSC: b.IFSC, AccountNumberMasked: b.AccountNumberMasked,
		}
	}
	return out
}

func mapDocumentSettingsError(w http.ResponseWriter, log *slog.Logger, r *http.Request, what string, err error) {
	switch {
	case httpanswer.WriteInputRefusal(w, err):
	case errors.Is(err, documentsettings.ErrVersionConflict):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeDocumentSettingsVersionConflict,
			"the settings changed since you loaded them; reload and try again")
	case errors.Is(err, documentsettings.ErrInvalid):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed, err.Error())
	default:
		log.ErrorContext(r.Context(), what+" failed", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
	}
}

func handleGetDocumentSettings(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		v, err := a.Queries.GetDocumentSettings.Handle(r.Context(), query.GetDocumentSettingsQuery{TenantID: tenant.ID(effTenant)})
		if err != nil {
			mapDocumentSettingsError(w, log, r, "get document settings", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, documentSettingsToDto(v))
	})
}

func handlePutDocumentSettings(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, actor, op, ok := scheduleActor(w, r)
		if !ok {
			return
		}
		var req SaveDocumentSettingsRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		if req.ExpectedVersion == nil {
			httpanswer.WriteFieldProblem(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed, "expected_version is required",
				map[string][]string{"expected_version": {humantext.CodeRequired}})
			return
		}
		err := a.Commands.SaveDocumentSettings.Handle(r.Context(), command.SaveDocumentSettingsCommand{
			TenantID: tid, Fields: req.domain(), ExpectedVersion: *req.ExpectedVersion,
			By: documentsettings.Author{MembershipID: actor, OperatorID: op},
		})
		httpanswer.Answer(w, r, httpanswer.Mutation[DocumentSettingsDto]{
			Log: log, What: "company settings: read document settings after save", Status: http.StatusOK, Err: err,
			MapErr: func(w http.ResponseWriter, err error) {
				mapDocumentSettingsError(w, log, r, "save document settings", err)
			},
			MayRead: func(ctx context.Context) bool {
				return authn.Satisfies(ctx, permission.IdentityPermissions.CompanySettings.Read)
			},
			Read: func(ctx context.Context) (DocumentSettingsDto, error) {
				v, rerr := a.Queries.GetDocumentSettings.Handle(ctx, query.GetDocumentSettingsQuery{TenantID: tid})
				return documentSettingsToDto(v), rerr
			},
			Hidden:    func(error) bool { return false },
			WriteJSON: httpanswer.WriteJSON,
		})
	})
}
