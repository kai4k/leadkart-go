// Package contactupload is a staff member's bulk upload of raw contacts: the log of one import (its file, who, when, how many rows
// landed) and the one approval that verifies the upload's open contacts as a batch (marketplace D15). It is its own aggregate; the
// contacts it created carry its id and are verified one by one, each in its own unit, by the approval's event.
package contactupload

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// ErrInvalid is the sentinel of an upload's invariant violations.
var ErrInvalid = errors.New("contactupload: invalid")

// ErrNotFound is returned when the upload does not exist.
var ErrNotFound = errors.New("contactupload: not found")

// ErrAlreadyApproved says the upload has its approval: it is given once.
var ErrAlreadyApproved = errors.New("contactupload: already approved")

// ErrNotUploader says a chunk came from a staff member other than the one who started the upload.
var ErrNotUploader = errors.New("contactupload: another staff member's upload")

// ErrExists says an upload with the id was written already (two first chunks raced): the caller retries and finds it.
var ErrExists = errors.New("contactupload: already exists")

// MaxFileNameRunes bounds the file name, as the bulk import contract does.
const MaxFileNameRunes = 255

// MaxReasonRunes bounds an approval's reason.
const MaxReasonRunes = 500

// ID is the upload's id: the import id the browser minted for the file.
type ID string

// String returns the id as text.
func (i ID) String() string { return string(i) }

// Approval is the one decision that verifies an upload's open contacts: the tier, the sale limit and price they are published
// with, why, who and when. [Upload.Approve] fixes the tier's base price, and its sale limit when none was typed.
type Approval struct {
	Tier               platformlead.Tier
	SaleLimit          *int
	PriceOverridePaisa *int64
	BasePricePaisa     int64
	Reason             string
	By                 unverifiedcontact.MembershipID
	At                 time.Time
}

// Upload is the aggregate root.
type Upload struct {
	id         ID
	fileName   string
	uploadedBy unverifiedcontact.MembershipID
	uploadedAt time.Time
	rows       int
	created    int
	approval   *Approval
}

// New starts the log of an import: no rows have landed yet.
func New(id ID, fileName string, uploadedBy unverifiedcontact.MembershipID, now time.Time) (*Upload, error) {
	if _, err := uuid.Parse(strings.TrimSpace(id.String())); err != nil {
		return nil, fmt.Errorf("%w: id must be a uuid", ErrInvalid)
	}
	name, err := fieldcheck.Text(ErrInvalid, "file_name", fileName, MaxFileNameRunes, false)
	if err != nil {
		return nil, err
	}
	if _, err := uuid.Parse(strings.TrimSpace(uploadedBy.String())); err != nil {
		return nil, fmt.Errorf("%w: uploader must be a membership id", ErrInvalid)
	}
	if now.IsZero() {
		return nil, fmt.Errorf("%w: now required", ErrInvalid)
	}
	return &Upload{id: id, fileName: name, uploadedBy: uploadedBy, uploadedAt: now}, nil
}

// Snapshot is the persistence form of an upload.
type Snapshot struct {
	ID         ID
	FileName   string
	UploadedBy unverifiedcontact.MembershipID
	UploadedAt time.Time
	Rows       int
	Created    int
	Approval   *Approval
}

// UnmarshalFromDB rehydrates an upload without re-validating (trusted storage).
func UnmarshalFromDB(s Snapshot) *Upload {
	var ap *Approval
	if s.Approval != nil {
		c := *s.Approval
		c.SaleLimit, c.PriceOverridePaisa = cloneInt(s.Approval.SaleLimit), cloneInt64(s.Approval.PriceOverridePaisa)
		ap = &c
	}
	return &Upload{id: s.ID, fileName: s.FileName, uploadedBy: s.UploadedBy, uploadedAt: s.UploadedAt, rows: s.Rows, created: s.Created, approval: ap}
}

// ID returns the upload's id.
func (u *Upload) ID() ID { return u.id }

// FileName returns the file the rows came from.
func (u *Upload) FileName() string { return u.fileName }

// UploadedBy returns who uploaded it.
func (u *Upload) UploadedBy() unverifiedcontact.MembershipID { return u.uploadedBy }

// UploadedAt returns when its first chunk landed.
func (u *Upload) UploadedAt() time.Time { return u.uploadedAt }

// Rows returns how many rows its committed chunks held.
func (u *Upload) Rows() int { return u.rows }

// Created returns how many contacts its committed chunks created.
func (u *Upload) Created() int { return u.created }

// Approval returns a copy of the upload's approval, or nil while it has none.
func (u *Upload) Approval() *Approval {
	if u.approval == nil {
		return nil
	}
	c := *u.approval
	c.SaleLimit, c.PriceOverridePaisa = cloneInt(u.approval.SaleLimit), cloneInt64(u.approval.PriceOverridePaisa)
	return &c
}

// AddChunk extends the log with one committed chunk (refused once the upload is approved: [ErrAlreadyApproved]): rows received and contacts created (a chunk commits whole, so they agree).
func (u *Upload) AddChunk(rows, created int) error {
	if u.approval != nil {
		return ErrAlreadyApproved // the approval covers the contacts that existed when it was given
	}
	if rows < 1 || created != rows {
		return fmt.Errorf("%w: a committed chunk has %d rows and created %d", ErrInvalid, rows, created)
	}
	u.rows += rows
	u.created += created
	return nil
}

// Approve records the upload's one approval on the tier's terms of this moment. The tier, the sale limit and the price override are judged as a verify judges them,
// and the reason is required. A second approval is [ErrAlreadyApproved].
func (u *Upload) Approve(a Approval, tier platformlead.TierConfig, by unverifiedcontact.MembershipID, now time.Time) error {
	if u.approval != nil {
		return ErrAlreadyApproved
	}
	if _, err := uuid.Parse(strings.TrimSpace(by.String())); err != nil {
		return fmt.Errorf("%w: approver must be a membership id", ErrInvalid)
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrInvalid)
	}
	reason := strings.TrimSpace(a.Reason)
	if reason == "" {
		return fieldcheck.Invalid(ErrInvalid, "reason", "reason_required", "an approval needs a reason")
	}
	if err := textlimit.Chars("reason", reason, MaxReasonRunes); err != nil {
		return fieldcheck.Invalid(ErrInvalid, "reason", "too_long", "reason must be at most %d characters", MaxReasonRunes)
	}
	if err := platformlead.CheckPublishInput(a.Tier, a.SaleLimit, a.PriceOverridePaisa); err != nil {
		return err
	}
	a.Reason, a.By, a.At = reason, by, now
	if a.SaleLimit == nil {
		a.SaleLimit = &tier.DefaultSaleLimit
	}
	a.BasePricePaisa = tier.BasePricePaisa
	a.SaleLimit, a.PriceOverridePaisa = cloneInt(a.SaleLimit), cloneInt64(a.PriceOverridePaisa)
	u.approval = &a
	return nil
}

func cloneInt(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneInt64(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// Snapshot returns the persistence form of the upload (the reader's records carry it).
func (u *Upload) Snapshot() Snapshot {
	return Snapshot{ID: u.id, FileName: u.fileName, UploadedBy: u.uploadedBy, UploadedAt: u.uploadedAt, Rows: u.rows, Created: u.created, Approval: u.Approval()}
}
