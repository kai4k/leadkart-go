// Package sources turns another module's records into printed documents: one loader per kind, and
// the letterhead all of them share. The records arrive through the readers declared here, which the
// composition root binds with bridges (modules never import each other).
package sources

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/gststate"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
)

// LetterheadReader reads what the issuing company prints at the head of a document.
type LetterheadReader interface {
	CompanyProfile(ctx context.Context, tenantID tenancy.ID) (query.CompanyFacts, error)
	// ValidLicences answers the drug licences valid on day.
	ValidLicences(ctx context.Context, tenantID tenancy.ID, day time.Time) ([]query.LicenceFacts, error)
	PrintSettings(ctx context.Context, tenantID tenancy.ID) (query.PrintFacts, error)
}

// FileOpener opens a stored file's bytes.
type FileOpener interface {
	Handle(ctx context.Context, q query.GetFileQuery) (query.FileContent, error)
}

// Letterheads builds a company's letterhead.
type Letterheads struct {
	reader LetterheadReader
	files  FileOpener
}

// NewLetterheads wires the letterhead.
func NewLetterheads(r LetterheadReader, files FileOpener) Letterheads {
	if r == nil || files == nil {
		panic("sources: NewLetterheads reader and files required")
	}
	return Letterheads{reader: r, files: files}
}

// Letterhead merges the company's profile, the licences valid on day and its print settings, with
// the logo and the signature when they are set.
func (l Letterheads) Letterhead(ctx context.Context, tenantID tenancy.ID, day time.Time) (printdoc.Letterhead, error) {
	company, err := l.reader.CompanyProfile(ctx, tenantID)
	if err != nil {
		return printdoc.Letterhead{}, fmt.Errorf("company profile: %w", err)
	}
	licences, err := l.reader.ValidLicences(ctx, tenantID, day)
	if err != nil {
		return printdoc.Letterhead{}, fmt.Errorf("licences: %w", err)
	}
	settings, err := l.reader.PrintSettings(ctx, tenantID)
	if err != nil {
		return printdoc.Letterhead{}, fmt.Errorf("print settings: %w", err)
	}
	return l.build(ctx, tenantID, company, licences, settings)
}

// Snapshot is the letterhead of a seller as a document recorded it at issue.
func (l Letterheads) Snapshot(ctx context.Context, tenantID tenancy.ID, s query.SellerFacts) (printdoc.Letterhead, error) {
	return l.build(ctx, tenantID, s.Company, s.Licences, s.Print)
}

func (l Letterheads) build(ctx context.Context, tenantID tenancy.ID, company query.CompanyFacts, licences []query.LicenceFacts, settings query.PrintFacts) (_ printdoc.Letterhead, err error) {
	head := printdoc.Letterhead{
		LegalName: company.LegalName, DisplayName: company.DisplayName,
		AddressLines: companyAddress(company),
		StateCode:    company.StateCode, StateName: stateName(company.StateCode),
		GSTIN: company.GSTIN, PAN: company.PAN,
		Phone: settings.Phone, Email: settings.Email, Website: settings.Website,
		SignatoryName: settings.SignatoryName, SignatoryTitle: settings.SignatoryTitle,
	}
	for _, licence := range licences {
		head.Licences = append(head.Licences, printdoc.Licence{Forms: licence.Forms, Number: licence.Number, ValidTo: licence.ValidTo})
	}
	if head.Logo, err = l.picture(ctx, tenantID, settings.LogoFileID); err != nil {
		return printdoc.Letterhead{}, fmt.Errorf("logo: %w", err)
	}
	if head.Signature, err = l.picture(ctx, tenantID, settings.SignatureFileID); err != nil {
		return printdoc.Letterhead{}, fmt.Errorf("signature: %w", err)
	}
	return head, nil
}

func (l Letterheads) picture(ctx context.Context, tenantID tenancy.ID, id string) (_ *printdoc.Image, err error) {
	if id == "" {
		return nil, nil //nolint:nilnil // no picture set is a letterhead without one
	}
	content, err := l.files.Handle(ctx, query.GetFileQuery{TenantID: tenantID, ID: file.ID(id)})
	if err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}
	defer func() { err = errors.Join(err, content.Body.Close()) }()
	body, err := io.ReadAll(content.Body)
	if err != nil {
		return nil, fmt.Errorf("read: %w", err)
	}
	return &printdoc.Image{PNG: body}, nil
}

func companyAddress(c query.CompanyFacts) []string {
	place := c.City
	if c.District != "" && !strings.EqualFold(c.District, c.City) {
		place = joinNonBlank(", ", place, c.District)
	}
	return nonBlank(c.Street, joinNonBlank(" ", place, c.Pincode))
}

func nonBlank(parts ...string) []string {
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func joinNonBlank(sep string, parts ...string) string { return strings.Join(nonBlank(parts...), sep) }

// stateName is blank for a code that is not recorded.
func stateName(code string) string {
	state, err := gststate.ByCode(code)
	if err != nil {
		return ""
	}
	return state.Name
}

// supplierParty is a supplier or job worker as the other side of a document.
func supplierParty(title string, s query.SupplierFacts) printdoc.Party {
	var licences []string
	if s.DrugLicence != "" {
		licences = append(licences, "DL "+s.DrugLicence)
	}
	if s.MfgLicence != "" {
		licences = append(licences, "MfgL "+s.MfgLicence)
	}
	return printdoc.Party{
		Title: title, Name: s.Name, AddressLines: nonBlank(strings.Split(s.Address, "\n")...),
		StateCode: s.StateCode, StateName: stateName(s.StateCode), GSTIN: s.GSTIN, PAN: s.PAN,
		DrugLicences: strings.Join(licences, ", "), Phone: s.Phone, Email: s.Email,
	}
}

// dateLayout is how a date travels to a template.
const dateLayout = "2006-01-02"

func dateText(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return t.Format(dateLayout)
}

// load answers one record, turning a record that is not there into [printdoc.ErrSourceNotFound].
func load[T any](ctx context.Context, q printdoc.LoadQuery, read func(context.Context, tenancy.ID, string) (T, error)) (T, error) {
	facts, err := read(ctx, q.TenantID, q.SourceID)
	if errors.Is(err, query.ErrFactsNotFound) {
		return facts, printdoc.ErrSourceNotFound
	}
	if err != nil {
		return facts, fmt.Errorf("read source: %w", err)
	}
	return facts, nil
}

// document is a loaded document.
type document struct {
	meta printdoc.Meta
	data printdoc.Picturer
}

// Meta identifies the document.
func (d document) Meta() printdoc.Meta { return d.meta }

// Data is what its template reads.
func (d document) Data() printdoc.Picturer { return d.data }
