// Package documentsettings is what a company prints on its documents besides the document itself:
// letterhead images and contacts, signatory, the bank account and UPI id money is paid to, terms,
// and the labels of each copy. One per company. Pure rules, no infrastructure.
package documentsettings

import (
	"errors"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/humantext"
	"github.com/leadkart/leadkart-go/internal/common/phone"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrInvalid means a value is refused; a field refusal matching it names the field. Map to HTTP 422.
var ErrInvalid = errors.New("document settings: invalid")

// ErrNotFound means a company has no stored row. A [Repository] answers the defaults for it instead.
var ErrNotFound = errors.New("document settings: not found")

// ErrVersionConflict means the settings changed since the caller read them. Map to HTTP 409.
var ErrVersionConflict = errors.New("document settings: version conflict")

const (
	maxPhone          = 20
	maxEmail          = 254
	maxWebsite        = 200
	maxSignatoryName  = 100
	maxSignatoryTitle = 60
	maxUPIID          = 255
	maxInvoiceTerms   = 2000
	maxDeclaration    = 1000
	maxJurisdiction   = 100
	maxCopies         = 3
	maxCopyLabel      = 40

	codeInvalid = "invalid"
)

var upiRE = regexp.MustCompile(`^[a-zA-Z0-9.\-_]{2,256}@[a-zA-Z]{2,64}$`)

// Fields are the editable settings.
type Fields struct {
	LogoFileID         string
	SignatureFileID    string
	Phone              string // E.164 Indian mobile
	Email              string
	Website            string
	SignatoryName      string
	SignatoryTitle     string
	PrintBankAccountID string
	UPIID              string
	ShowUPIQR          bool
	InvoiceTerms       string // may run over several lines
	Declaration        string // may run over several lines
	Jurisdiction       string
	// CopyLabels names each copy of a kind, in order; an empty list is one unlabelled copy.
	CopyLabels map[string][]string
}

func (f Fields) clone() Fields {
	f.CopyLabels = maps.Clone(f.CopyLabels)
	for k, v := range f.CopyLabels {
		f.CopyLabels[k] = slices.Clone(v)
	}
	return f
}

func invalid(field, code string) error {
	return fieldcheck.Invalid(ErrInvalid, field, code, "%s is %s", field, code)
}

// Clean answers f as it would be stored, or the first field it refuses.
func (f Fields) Clean() (Fields, error) {
	out := f.clone()
	if err := out.cleanIDs(); err != nil {
		return Fields{}, err
	}
	if err := out.cleanTexts(); err != nil {
		return Fields{}, err
	}
	if err := out.cleanContacts(); err != nil {
		return Fields{}, err
	}
	labels, err := cleanCopyLabels(f.CopyLabels)
	if err != nil {
		return Fields{}, err
	}
	out.CopyLabels = labels
	return out, nil
}

func (f *Fields) cleanIDs() error {
	for _, ref := range []struct {
		field string
		id    *string
	}{
		{"logo_file_id", &f.LogoFileID},
		{"signature_file_id", &f.SignatureFileID},
		{"print_bank_account_id", &f.PrintBankAccountID},
	} {
		if *ref.id == "" {
			continue
		}
		id, err := uuid.Parse(*ref.id)
		if err != nil {
			return invalid(ref.field, "invalid_id")
		}
		*ref.id = id.String()
	}
	return nil
}

func (f *Fields) cleanTexts() error {
	for _, t := range []struct {
		field     string
		value     *string
		max       int
		multiline bool
	}{
		{"phone", &f.Phone, maxPhone, false},
		{"email", &f.Email, maxEmail, false},
		{"website", &f.Website, maxWebsite, false},
		{"signatory_name", &f.SignatoryName, maxSignatoryName, false},
		{"signatory_title", &f.SignatoryTitle, maxSignatoryTitle, false},
		{"upi_id", &f.UPIID, maxUPIID, false},
		{"invoice_terms", &f.InvoiceTerms, maxInvoiceTerms, true},
		{"declaration", &f.Declaration, maxDeclaration, true},
		{"jurisdiction", &f.Jurisdiction, maxJurisdiction, false},
	} {
		v := strings.TrimSpace(strings.ReplaceAll(*t.value, "\r\n", "\n"))
		if utf8.RuneCountInString(v) > t.max {
			return invalid(t.field, humantext.CodeTooLong)
		}
		lines := []string{v}
		if t.multiline {
			lines = strings.Split(v, "\n")
		}
		for _, line := range lines {
			if !humantext.Valid(line) {
				return invalid(t.field, humantext.Code)
			}
		}
		*t.value = v
	}
	if f.SignatoryTitle == "" {
		f.SignatoryTitle = DefaultSignatoryTitle
	}
	return nil
}

func (f *Fields) cleanContacts() error {
	if f.Phone != "" {
		n, ok := phone.ParseIndianMobile(f.Phone)
		if !ok {
			return invalid("phone", codeInvalid)
		}
		f.Phone = n.String()
	}
	if f.Email != "" {
		local, domain, ok := strings.Cut(f.Email, "@")
		if !ok || local == "" || domain == "" || strings.Contains(domain, "@") || strings.ContainsRune(f.Email, ' ') {
			return invalid("email", codeInvalid)
		}
	}
	if f.Website != "" {
		u, err := url.Parse(f.Website)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return invalid("website", codeInvalid)
		}
	}
	if f.UPIID != "" && !upiRE.MatchString(f.UPIID) {
		return invalid("upi_id", codeInvalid)
	}
	if f.ShowUPIQR && f.UPIID == "" {
		return invalid("upi_id", humantext.CodeRequired)
	}
	return nil
}

// cleanCopyLabels answers a label list for every configurable kind: the given one, else the default.
func cleanCopyLabels(given map[string][]string) (map[string][]string, error) {
	out := defaultCopyLabels()
	for _, k := range slices.Sorted(maps.Keys(given)) {
		field := "copy_labels." + k
		if _, ok := out[k]; !ok || len(given[k]) > maxCopies {
			return nil, invalid(field, codeInvalid)
		}
		labels := make([]string, 0, len(given[k]))
		for _, l := range given[k] {
			l = strings.TrimSpace(l)
			if l == "" || utf8.RuneCountInString(l) > maxCopyLabel || !humantext.Valid(l) {
				return nil, invalid(field, codeInvalid)
			}
			labels = append(labels, l)
		}
		out[k] = labels
	}
	return out, nil
}

// Author is who saved: a member (with the operator impersonating them, if any).
type Author struct {
	MembershipID membership.ID
	OperatorID   string // the impersonating operator's person id
}

// Settings is the aggregate root, one per company.
type Settings struct {
	tenantID  tenant.ID
	fields    Fields
	version   int64
	updatedAt time.Time
	updatedBy Author
}

// New is the unsaved settings of a company: the defaults at version 0.
func New(tenantID tenant.ID) (*Settings, error) {
	if tenantID == "" {
		return nil, invalid("tenant_id", humantext.CodeRequired)
	}
	return &Settings{tenantID: tenantID, fields: Defaults()}, nil
}

// Snapshot is the stored shape, for [UnmarshalFromDB].
type Snapshot struct {
	TenantID  tenant.ID
	Fields    Fields
	Version   int64
	UpdatedAt time.Time
	UpdatedBy Author
}

// UnmarshalFromDB rehydrates stored settings; it does not validate.
func UnmarshalFromDB(s Snapshot) *Settings {
	return &Settings{tenantID: s.TenantID, fields: s.Fields.clone(), version: s.Version, updatedAt: s.UpdatedAt, updatedBy: s.UpdatedBy}
}

// Replace saves f over the settings the caller read at expectedVersion.
func (s *Settings) Replace(f Fields, expectedVersion int64, by Author, now time.Time) error {
	if expectedVersion != s.version {
		return ErrVersionConflict
	}
	clean, err := f.Clean()
	if err != nil {
		return err
	}
	s.fields, s.updatedBy, s.updatedAt = clean, by, now
	s.version++
	return nil
}

// TenantID is the company.
func (s *Settings) TenantID() tenant.ID { return s.tenantID }

// Fields are the settings.
func (s *Settings) Fields() Fields { return s.fields.clone() }

// CopyLabels are the labels of a kind's copies: nil for a kind that takes none, the default for a
// kind the stored settings predate, empty for one unlabelled copy.
func (s *Settings) CopyLabels(kind string) []string {
	labels, ok := s.fields.CopyLabels[kind]
	if !ok {
		return defaultCopyLabels()[kind]
	}
	return slices.Clone(labels)
}

// Version is what the next save must name; 0 before the first.
func (s *Settings) Version() int64 { return s.version }

// UpdatedAt is when it was last saved; zero before the first.
func (s *Settings) UpdatedAt() time.Time { return s.updatedAt }

// UpdatedBy is who last saved it.
func (s *Settings) UpdatedBy() Author { return s.updatedBy }
