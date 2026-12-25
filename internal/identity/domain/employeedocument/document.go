// Package employeedocument is a member's employee documents (identity proof, offer letter, ...). A
// document names a stored file and is archived, never deleted (ADR 0071).
package employeedocument

import (
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Purpose is the documents purpose a file must have to be attached.
const Purpose = "employee_document"

// MaxActive is how many active documents a member keeps.
const MaxActive = 50

const (
	titleMax  = 120
	reasonMax = 500
)

// ErrNotFound is the refusal for a document the company does not have.
var ErrNotFound = errors.New("employee document: not found")

// The other refusals of the aggregate.
var (
	ErrInvalid      = errors.New("employee document: invalid")
	ErrFileNotFound = errors.New("employee document: file not found")
	ErrFileAttached = errors.New("employee document: file already attached")
	ErrTooMany      = errors.New("employee document: too many active documents")
)

// ID identifies a document.
type ID string

// ParseID reads an ID; anything but a UUID is [ErrNotFound].
func ParseID(raw string) (ID, error) {
	u, err := uuid.Parse(raw)
	if err != nil {
		return "", ErrNotFound
	}
	return ID(u.String()), nil
}

// Kind is what a document is.
type Kind string

// The kinds.
const (
	KindIDProof      Kind = "id_proof"
	KindAddressProof Kind = "address_proof"
	KindPAN          Kind = "pan"
	KindOfferLetter  Kind = "offer_letter"
	KindOther        Kind = "other"
)

var kinds = map[Kind]bool{KindIDProof: true, KindAddressProof: true, KindPAN: true, KindOfferLetter: true, KindOther: true}

// Author is who did something: a member of the company, or the LeadKart person behind the call.
type Author struct {
	MembershipID     memberid.ID
	OperatorPersonID string
}

func (a Author) known() bool { return (a.MembershipID == "") != (a.OperatorPersonID == "") }

// File is what the documents module says a file is; Found is false when the company has no such file.
type File struct {
	Purpose     string
	ContentType string
	SizeBytes   int64
	Found       bool
}

// State is a document's stored fields.
type State struct {
	ID            ID
	TenantID      tenancy.ID
	Member        memberid.ID
	Kind          Kind
	Title         string
	FileID        string
	ContentType   string
	SizeBytes     int64
	UploadedBy    Author
	UploadedAt    time.Time
	ArchivedBy    Author
	ArchivedAt    time.Time // zero while active
	ArchiveReason string
}

// Document is one document of a member.
type Document struct {
	s      State
	events []any
}

// Attach is what [New] takes.
type Attach struct {
	ID       ID
	TenantID tenancy.ID
	Member   memberid.ID
	Kind     Kind
	Title    string
	FileID   string
	By       Author
}

// New attaches file to a member.
func New(in Attach, file File, now time.Time) (*Document, error) {
	if !file.Found {
		return nil, ErrFileNotFound
	}
	if file.Purpose != Purpose {
		return nil, fieldcheck.Invalid(ErrInvalid, "file_id", "wrong_purpose", "the file was not uploaded as an employee document")
	}
	if !kinds[in.Kind] {
		return nil, fieldcheck.Invalid(ErrInvalid, "kind", "invalid", "unknown kind %q", in.Kind)
	}
	title, err := fieldcheck.Text(ErrInvalid, "title", in.Title, titleMax, false)
	if err != nil {
		return nil, err
	}
	if in.ID == "" || in.TenantID == "" || in.Member == "" || !in.By.known() || now.IsZero() {
		return nil, ErrInvalid
	}
	d := &Document{s: State{
		ID: in.ID, TenantID: in.TenantID, Member: in.Member, Kind: in.Kind, Title: title, FileID: in.FileID,
		ContentType: file.ContentType, SizeBytes: file.SizeBytes, UploadedBy: in.By, UploadedAt: now.UTC(),
	}}
	d.events = append(d.events, Added{TenantID: in.TenantID, Member: in.Member, ID: in.ID, Kind: in.Kind, At: now.UTC()})
	return d, nil
}

// Archive retires the document; the file stays. It reports whether anything changed.
func (d *Document) Archive(by Author, reason string, now time.Time) (bool, error) {
	text, err := fieldcheck.Text(ErrInvalid, "reason", reason, reasonMax, false)
	if err != nil {
		return false, err
	}
	if !by.known() || now.IsZero() {
		return false, ErrInvalid
	}
	if !d.s.ArchivedAt.IsZero() {
		return false, nil
	}
	d.s.ArchivedBy, d.s.ArchivedAt, d.s.ArchiveReason = by, now.UTC(), text
	d.events = append(d.events, Archived{TenantID: d.s.TenantID, Member: d.s.Member, ID: d.s.ID, Kind: d.s.Kind, At: now.UTC()})
	return true, nil
}

// State is a copy of the document's fields.
func (d *Document) State() State { return d.s }

// UnmarshalFromDB rebuilds a stored document.
func UnmarshalFromDB(s State) *Document { return &Document{s: s} }

// PullEvents drains the events of the changes since the last call.
func (d *Document) PullEvents() []any {
	out := d.events
	d.events = nil
	return out
}
