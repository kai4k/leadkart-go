// Package file is an uploaded letterhead image (a logo or a signature): re-encoded as PNG, kept in
// the object store and never rewritten or deleted (ADR 0091). Pure rules, no infrastructure.
package file

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrInvalid is the sentinel for a file that cannot be built.
var ErrInvalid = errors.New("file: invalid")

// ErrNotFound is the answer for no file with that id in the caller's company. Map to HTTP 404.
var ErrNotFound = errors.New("file: not found")

// ContentType is the type every kept file has.
const ContentType = "image/png"

const maxNameRunes = 200

// ID is a UUIDv7.
type ID string

// String returns the UUID text.
func (id ID) String() string { return string(id) }

// Author is who uploaded: a member of the company, or platform staff acting in it. Exactly one.
type Author struct {
	MembershipID     membership.ID
	OperatorPersonID string
}

// File is the aggregate root.
type File struct {
	id           ID
	tenantID     tenant.ID
	purpose      Purpose
	sizeBytes    int64
	width        int
	height       int
	sha256       [sha256.Size]byte
	originalName string
	author       Author
	createdAt    time.Time
}

// New describes the normalised picture png of width×height pixels.
func New(id ID, tenantID tenant.ID, purpose Purpose, png []byte, width, height int, originalName string, author Author, now time.Time) (*File, error) {
	rule, known := Purposes[purpose]
	switch {
	case id == "" || tenantID == "" || now.IsZero():
		return nil, fmt.Errorf("%w: id, tenant and time required", ErrInvalid)
	case !known:
		return nil, fmt.Errorf("%w: unknown purpose", ErrInvalid)
	case (author.MembershipID == "") == (author.OperatorPersonID == ""):
		return nil, fmt.Errorf("%w: exactly one author required", ErrInvalid)
	case len(png) == 0 || int64(len(png)) > rule.MaxBytes:
		return nil, fmt.Errorf("%w: size", ErrInvalid)
	case width < 1 || height < 1 || width > rule.MaxSide || height > rule.MaxSide:
		return nil, fmt.Errorf("%w: dimensions", ErrInvalid)
	}
	return &File{
		id: id, tenantID: tenantID, purpose: purpose, sizeBytes: int64(len(png)), width: width, height: height,
		sha256: sha256.Sum256(png), originalName: shortName(originalName), author: author, createdAt: now.UTC(),
	}, nil
}

// shortName keeps the first 200 characters of a name, without what a text column refuses.
func shortName(name string) string {
	r := []rune(strings.ReplaceAll(strings.ToValidUTF8(name, ""), "\x00", ""))
	if len(r) > maxNameRunes {
		r = r[:maxNameRunes]
	}
	return string(r)
}

// Stored is a file as the database holds it.
type Stored struct {
	ID           ID
	TenantID     tenant.ID
	Purpose      Purpose
	SizeBytes    int64
	Width        int
	Height       int
	SHA256       []byte
	OriginalName string
	Author       Author
	CreatedAt    time.Time
}

// UnmarshalFromDB rebuilds a stored file; it does not validate.
func UnmarshalFromDB(s Stored) *File {
	f := &File{
		id: s.ID, tenantID: s.TenantID, purpose: s.Purpose, sizeBytes: s.SizeBytes, width: s.Width, height: s.Height,
		originalName: s.OriginalName, author: s.Author, createdAt: s.CreatedAt.UTC(),
	}
	copy(f.sha256[:], s.SHA256)
	return f
}

// ID is the file's id.
func (f *File) ID() ID { return f.id }

// TenantID is the company that owns it.
func (f *File) TenantID() tenant.ID { return f.tenantID }

// Purpose is what it is for.
func (f *File) Purpose() Purpose { return f.purpose }

// SizeBytes is the size of the kept PNG.
func (f *File) SizeBytes() int64 { return f.sizeBytes }

// Width in pixels.
func (f *File) Width() int { return f.width }

// Height in pixels.
func (f *File) Height() int { return f.height }

// SHA256 is the hash of the kept PNG.
func (f *File) SHA256() []byte { return f.sha256[:] }

// OriginalName is the uploaded file's name, at most 200 characters.
func (f *File) OriginalName() string { return f.originalName }

// Author is who uploaded it.
func (f *File) Author() Author { return f.author }

// CreatedAt is when it was uploaded.
func (f *File) CreatedAt() time.Time { return f.createdAt }

// ObjectKey is where its bytes are in the store.
func (f *File) ObjectKey() string {
	return "t/" + f.tenantID.String() + "/files/" + f.id.String() + ".png"
}
