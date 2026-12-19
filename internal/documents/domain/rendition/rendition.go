// Package rendition is one archived PDF of one version of one business document. The first rendition
// of a key is served ever after: it is never changed or deleted (ADR 0091).
package rendition

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrInvalid means a rendition cannot be built.
var ErrInvalid = errors.New("rendition: invalid")

// ErrNotFound means the company has no such rendition.
var ErrNotFound = errors.New("rendition: not found")

// ErrKeyTaken means the key already has a rendition.
var ErrKeyTaken = errors.New("rendition: key already archived")

const (
	maxNumberRunes = 60
	maxParamsRunes = 64
)

// ID is a UUIDv7.
type ID string

// String returns the UUID text.
func (id ID) String() string { return string(id) }

// Variant is which copies a PDF holds.
type Variant string

// The variants: print holds every labelled copy, share the first one.
const (
	VariantPrint Variant = "print"
	VariantShare Variant = "share"
)

// Trigger is why a rendition was made.
type Trigger string

// The triggers.
const (
	TriggerIssued    Trigger = "issued"
	TriggerRequested Trigger = "requested"
)

// Author is who asked for it: a member of the company, platform staff acting in it, or nobody.
type Author struct {
	MembershipID     membership.ID
	OperatorPersonID string
}

// Key is what one archived PDF is of.
type Key struct {
	Kind          kind.Slug
	SourceID      string
	SourceVersion int64
	Variant       Variant
	ParamsKey     string
}

// Rendition is the aggregate root.
type Rendition struct {
	id              ID
	tenantID        tenant.ID
	key             Key
	number          string
	templateVersion int
	sha256          [sha256.Size]byte
	sizeBytes       int64
	pages           int
	trigger         Trigger
	author          Author
	renderedAt      time.Time
}

// New describes the archived copy of pdf.
func New(id ID, tenantID tenant.ID, key Key, number string, templateVersion int, pdf []byte, pages int, trigger Trigger, by Author, now time.Time) (*Rendition, error) {
	switch {
	case id == "" || tenantID == "" || now.IsZero():
		return nil, fmt.Errorf("%w: id, tenant and time required", ErrInvalid)
	case key.Kind == "" || key.SourceID == "" || key.SourceVersion < 0 || key.SourceVersion > math.MaxInt32:
		return nil, fmt.Errorf("%w: source", ErrInvalid)
	case key.Variant != VariantPrint && key.Variant != VariantShare:
		return nil, fmt.Errorf("%w: variant", ErrInvalid)
	case utf8.RuneCountInString(key.ParamsKey) > maxParamsRunes || utf8.RuneCountInString(number) > maxNumberRunes:
		return nil, fmt.Errorf("%w: text too long", ErrInvalid)
	case templateVersion < 1 || len(pdf) == 0 || pages < 1:
		return nil, fmt.Errorf("%w: content", ErrInvalid)
	case trigger != TriggerIssued && trigger != TriggerRequested:
		return nil, fmt.Errorf("%w: trigger", ErrInvalid)
	case by.MembershipID != "" && by.OperatorPersonID != "":
		return nil, fmt.Errorf("%w: at most one author", ErrInvalid)
	}
	return &Rendition{
		id: id, tenantID: tenantID, key: key, number: number, templateVersion: templateVersion,
		sha256: sha256.Sum256(pdf), sizeBytes: int64(len(pdf)), pages: pages, trigger: trigger, author: by, renderedAt: now.UTC(),
	}, nil
}

// Stored is a rendition as the database holds it.
type Stored struct {
	ID              ID
	TenantID        tenant.ID
	Key             Key
	Number          string
	TemplateVersion int
	SHA256          []byte
	SizeBytes       int64
	Pages           int
	Trigger         Trigger
	Author          Author
	RenderedAt      time.Time
}

// UnmarshalFromDB rebuilds a stored rendition; it does not validate.
func UnmarshalFromDB(s Stored) *Rendition {
	r := &Rendition{
		id: s.ID, tenantID: s.TenantID, key: s.Key, number: s.Number, templateVersion: s.TemplateVersion,
		sizeBytes: s.SizeBytes, pages: s.Pages, trigger: s.Trigger, author: s.Author, renderedAt: s.RenderedAt.UTC(),
	}
	copy(r.sha256[:], s.SHA256)
	return r
}

// ID is the rendition's id.
func (r *Rendition) ID() ID { return r.id }

// TenantID is the company that owns it.
func (r *Rendition) TenantID() tenant.ID { return r.tenantID }

// Key is what it is of.
func (r *Rendition) Key() Key { return r.key }

// Number is the document's number as printed.
func (r *Rendition) Number() string { return r.number }

// TemplateVersion is the template it was printed with.
func (r *Rendition) TemplateVersion() int { return r.templateVersion }

// SHA256 is the hash of the PDF.
func (r *Rendition) SHA256() []byte { return r.sha256[:] }

// SizeBytes is the size of the PDF.
func (r *Rendition) SizeBytes() int64 { return r.sizeBytes }

// Pages is how many pages it has.
func (r *Rendition) Pages() int { return r.pages }

// Trigger is why it was made.
func (r *Rendition) Trigger() Trigger { return r.trigger }

// Author is who asked for it.
func (r *Rendition) Author() Author { return r.author }

// RenderedAt is when it was made.
func (r *Rendition) RenderedAt() time.Time { return r.renderedAt }

// ObjectKey is where its bytes are in the store.
func (r *Rendition) ObjectKey() string {
	return "t/" + r.tenantID.String() + "/renditions/" + r.id.String() + ".pdf"
}
