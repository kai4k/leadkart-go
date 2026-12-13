// Package inbox owns the [Row] aggregate: one to-fix row of a per-row import kind, held in the
// company's Import inbox (ADR 0081). A commit holds the rows it could not place; the company edits
// and retries a row, or dismisses it with a reason. A row is never deleted: a resolved row keeps the
// record it became, a dismissed one its reason.
//
// A row's twin is an open row of the same kind, source key and payload: holding the row again (a
// re-run of the workbook) refreshes the twin rather than adding a second open row. The payload's
// fingerprint tells twins apart.
//
// The domain is pure: the app layer reads the payload (one JSON object), re-encodes it canonically,
// fingerprints it (SHA-256 of the canonical JSON) and names its source_key member; the kind is a
// bulk-import kind the app layer parses (the CHECK of imports.inbox_rows holds the closed list).
package inbox

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/humantext"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
)

// ErrInvalid is returned for a row or a change that breaks an invariant.
var ErrInvalid = errors.New("inbox: invalid")

// ErrClosed is returned for a change to a row that is no longer open (resolved or dismissed).
var ErrClosed = errors.New("inbox: the row is no longer open")

// MaxDismissReasonRunes bounds a dismissal's reason (the CHECK of imports.inbox_rows).
const MaxDismissReasonRunes = 300

// ID is a row's id (UUID).
type ID string

// String returns the UUID string.
func (i ID) String() string { return string(i) }

// Status is where a row stands.
type Status string

// The closed set of statuses (the CHECK of imports.inbox_rows).
const (
	StatusOpen      Status = "open"
	StatusResolved  Status = "resolved"
	StatusDismissed Status = "dismissed"
)

// FingerprintBytes is the length of a payload's fingerprint (SHA-256).
const FingerprintBytes = 32

// CodeParentDismissed is the reason of a row whose parent was dismissed (bulkimport's
// CodeParentDismissed, pinned equal by a test in app/command).
const CodeParentDismissed = "parent_dismissed"

// Landed is how a resolved row landed (bulkimport's row states, pinned equal by a test in
// app/command).
type Landed string

// The states a row resolves in.
const (
	LandedCreated      Landed = "created"
	LandedIncomplete   Landed = "incomplete"
	LandedAlreadyThere Landed = "already_there"
)

// Ref names a row of a kind by its source key: the parent a row waits for, or the row a duplicate
// repeats.
type Ref struct {
	Kind      string
	SourceKey string
}

// Reason is why a row is to fix: a code, the member at fault, the row it links to, the record it
// clashes with.
type Reason struct {
	Code     string
	Field    string
	Ref      *Ref
	RecordID string
}

// NewRowInput is a to-fix row as a commit holds it.
type NewRowInput struct {
	ID       ID
	TenantID tenant.ID
	// ImportID is the import that first held the row.
	ImportID string
	Kind     string
	// SourceKey is the row's key; "" when the key itself is the problem (blank, or over
	// [bulkimport.MaxSourceKeyRunes]): the payload keeps what was sent.
	SourceKey string
	// Payload is the row's canonical JSON; Fingerprint its SHA-256 (the app layer's).
	Payload     []byte
	Fingerprint []byte
	Reasons     []Reason
	WaitingFor  *Ref
	// Actor is who held the row: exactly one of a member or an operator person.
	Actor importlog.Actor
	Now   time.Time
}

// RowSnapshot is a row's whole state, as the adapter stores and rehydrates it.
type RowSnapshot struct {
	ID           ID
	TenantID     tenant.ID
	ImportID     string
	LastImportID string
	Kind         string
	SourceKey    string
	Fingerprint  []byte
	Payload      []byte
	Reasons      []Reason
	WaitingFor   *Ref
	Status       Status
	// RecordID and ResolvedState: the record a resolved row became, and how it landed.
	RecordID      string
	ResolvedState Landed
	DismissReason string
	DismissedBy   importlog.Actor
	CreatedBy     importlog.Actor
	// EditedBy and EditedAt: who last edited the row's payload, and when; zero for a row never edited.
	EditedBy  importlog.Actor
	EditedAt  time.Time
	CreatedAt time.Time
	UpdatedAt time.Time
	// Version counts the stored changes (the adapter's).
	Version int
}

// Row is one held to-fix row.
type Row struct {
	s RowSnapshot
}

// NewRow holds a to-fix row, open.
func NewRow(in NewRowInput) (*Row, error) {
	if err := checkNew(in); err != nil {
		return nil, err
	}
	now := in.Now.UTC()
	return &Row{s: RowSnapshot{
		ID: in.ID, TenantID: in.TenantID, ImportID: in.ImportID, LastImportID: in.ImportID, Kind: in.Kind,
		SourceKey: in.SourceKey, Fingerprint: slices.Clone(in.Fingerprint), Payload: slices.Clone(in.Payload),
		Reasons:    cloneReasons(in.Reasons),
		WaitingFor: cloneRef(in.WaitingFor), Status: StatusOpen, CreatedBy: in.Actor, CreatedAt: now, UpdatedAt: now,
	}}, nil
}

func checkNew(in NewRowInput) error {
	switch {
	case in.ID == "" || in.TenantID.IsZero() || in.ImportID == "":
		return fmt.Errorf("%w: id, tenant and import required", ErrInvalid)
	case strings.TrimSpace(in.Kind) == "":
		return fmt.Errorf("%w: kind required", ErrInvalid)
	case utf8.RuneCountInString(in.SourceKey) > bulkimport.MaxSourceKeyRunes:
		return fmt.Errorf("%w: source key longer than %d characters", ErrInvalid, bulkimport.MaxSourceKeyRunes)
	case len(in.Payload) == 0 || len(in.Fingerprint) != FingerprintBytes:
		return fmt.Errorf("%w: a payload and its fingerprint required", ErrInvalid)
	case in.Now.IsZero():
		return fmt.Errorf("%w: time required", ErrInvalid)
	}
	if err := in.Actor.CheckAuthor(); err != nil {
		return fmt.Errorf("%w: held by: %w", ErrInvalid, err)
	}
	if err := checkReasons(in.Reasons); err != nil {
		return err
	}
	return checkRef(in.WaitingFor)
}

func checkReasons(rs []Reason) error {
	if len(rs) == 0 {
		return fmt.Errorf("%w: a to-fix row has a reason", ErrInvalid)
	}
	for _, r := range rs {
		if strings.TrimSpace(r.Code) == "" {
			return fmt.Errorf("%w: a reason has a code", ErrInvalid)
		}
	}
	return nil
}

func checkRef(ref *Ref) error {
	if ref == nil {
		return nil
	}
	if strings.TrimSpace(ref.Kind) == "" || strings.TrimSpace(ref.SourceKey) == "" {
		return fmt.Errorf("%w: a parent is named by its kind and key", ErrInvalid)
	}
	return nil
}

// UnmarshalFromDB rehydrates a stored row. It does not validate.
func UnmarshalFromDB(s RowSnapshot) *Row {
	return &Row{s: clone(s)}
}

// Snapshot answers the row's whole state (a copy).
func (r *Row) Snapshot() RowSnapshot { return clone(r.s) }

func clone(s RowSnapshot) RowSnapshot {
	s.Fingerprint = slices.Clone(s.Fingerprint)
	s.Payload = slices.Clone(s.Payload)
	s.Reasons = cloneReasons(s.Reasons)
	s.WaitingFor = cloneRef(s.WaitingFor)
	return s
}

func cloneRef(ref *Ref) *Ref {
	if ref == nil {
		return nil
	}
	c := *ref
	return &c
}

// cloneReasons copies rs deeply (a reason's Ref is a pointer).
func cloneReasons(rs []Reason) []Reason {
	if rs == nil {
		return nil
	}
	out := make([]Reason, len(rs))
	for i, r := range rs {
		r.Ref = cloneRef(r.Ref)
		out[i] = r
	}
	return out
}

func (r *Row) open() error {
	if r.s.Status != StatusOpen {
		return fmt.Errorf("%w: %s", ErrClosed, r.s.Status)
	}
	return nil
}

// Edit replaces the open row's payload (a retry's edited row: its canonical JSON, fingerprint and
// source_key member). Every member is editable but the source key: the payload keeps the row's key,
// or, when the key was the problem, names a valid one, which becomes the row's. by is who edits it
// (exactly one of a member or an operator person); the row keeps its last editor and when.
func (r *Row) Edit(payload, fingerprint []byte, key string, by importlog.Actor, now time.Time) error {
	if err := r.open(); err != nil {
		return err
	}
	switch {
	case len(payload) == 0 || len(fingerprint) != FingerprintBytes:
		return fmt.Errorf("%w: a payload and its fingerprint required", ErrInvalid)
	case r.s.SourceKey != "" && key != r.s.SourceKey:
		return fmt.Errorf("%w: the source key is not editable", ErrInvalid)
	case strings.TrimSpace(key) == "" || utf8.RuneCountInString(key) > bulkimport.MaxSourceKeyRunes:
		return fmt.Errorf("%w: the source key is 1 to %d characters", ErrInvalid, bulkimport.MaxSourceKeyRunes)
	}
	if err := by.CheckAuthor(); err != nil {
		return fmt.Errorf("%w: edited by: %w", ErrInvalid, err)
	}
	r.s.Payload, r.s.Fingerprint, r.s.SourceKey, r.s.UpdatedAt = slices.Clone(payload), slices.Clone(fingerprint), key, now.UTC()
	r.s.EditedBy, r.s.EditedAt = by, now.UTC()
	return nil
}

// Resolve closes the open row as the record it became: created or incomplete when it landed,
// already there when its key had landed meanwhile.
func (r *Row) Resolve(recordID string, state Landed, now time.Time) error {
	if err := r.open(); err != nil {
		return err
	}
	switch {
	case strings.TrimSpace(recordID) == "":
		return fmt.Errorf("%w: record id required", ErrInvalid)
	case state != LandedCreated && state != LandedIncomplete && state != LandedAlreadyThere:
		return fmt.Errorf("%w: a row resolves created, incomplete or already there, not %q", ErrInvalid, state)
	}
	r.s.Status, r.s.RecordID, r.s.ResolvedState, r.s.UpdatedAt = StatusResolved, recordID, state, now.UTC()
	return nil
}

// Recheck keeps the open row to fix after a retry that did not land it: the retry's reasons (at least
// one) and the parent it now waits for, if any, replace the row's.
func (r *Row) Recheck(reasons []Reason, waitingFor *Ref, now time.Time) error {
	if err := r.open(); err != nil {
		return err
	}
	if err := checkReasons(reasons); err != nil {
		return err
	}
	if err := checkRef(waitingFor); err != nil {
		return err
	}
	r.s.Reasons, r.s.WaitingFor, r.s.UpdatedAt = cloneReasons(reasons), cloneRef(waitingFor), now.UTC()
	return nil
}

// HeldAgain keeps the open row to fix after a later hold of the same row (its twin: a re-run of the
// workbook, or the same row from another import): the new hold's reasons and the parent it waits
// for replace the row's, and the import is the last to have held it. The payload, key and first
// import stay.
func (r *Row) HeldAgain(importID string, reasons []Reason, waitingFor *Ref, now time.Time) error {
	if strings.TrimSpace(importID) == "" {
		return fmt.Errorf("%w: import required", ErrInvalid)
	}
	if err := r.Recheck(reasons, waitingFor, now); err != nil {
		return err
	}
	r.s.LastImportID = importID
	return nil
}

// Dismiss closes the open row for good, with the reason (trimmed, 1 to [MaxDismissReasonRunes]
// runes of human text). The row, its payload and its reasons are kept.
func (r *Row) Dismiss(reason string, actor importlog.Actor, now time.Time) error {
	if err := r.open(); err != nil {
		return err
	}
	reason = strings.TrimSpace(reason)
	switch {
	case reason == "":
		return fmt.Errorf("%w: %w", ErrInvalid, humantext.Required("reason"))
	case utf8.RuneCountInString(reason) > MaxDismissReasonRunes:
		return fmt.Errorf("%w: %w", ErrInvalid, humantext.TooLong("reason"))
	}
	if err := actor.CheckAuthor(); err != nil {
		return fmt.Errorf("%w: dismissed by: %w", ErrInvalid, err)
	}
	if err := humantext.Check("reason", reason); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	r.s.Status, r.s.DismissReason, r.s.DismissedBy, r.s.UpdatedAt = StatusDismissed, reason, actor, now.UTC()
	return nil
}

// ParentDismissed marks the open row's parent as dismissed: its reasons become [CodeParentDismissed],
// naming the parent it waited for, and it stays open (re-importing the parent's row, never claimed,
// lets it link again).
func (r *Row) ParentDismissed(now time.Time) error {
	if err := r.open(); err != nil {
		return err
	}
	r.s.Reasons, r.s.UpdatedAt = []Reason{{Code: CodeParentDismissed, Ref: cloneRef(r.s.WaitingFor)}}, now.UTC()
	return nil
}

// ID returns the row's id.
func (r *Row) ID() ID { return r.s.ID }

// TenantID returns the company the row is held in.
func (r *Row) TenantID() tenant.ID { return r.s.TenantID }

// ImportID returns the import that first held the row (its log line counts it).
func (r *Row) ImportID() string { return r.s.ImportID }

// LastImportID returns the import that last held or refreshed the row.
func (r *Row) LastImportID() string { return r.s.LastImportID }

// Kind returns the row's kind.
func (r *Row) Kind() string { return r.s.Kind }

// SourceKey returns the row's key ("" when the key was the problem).
func (r *Row) SourceKey() string { return r.s.SourceKey }

// Fingerprint returns the SHA-256 of the payload's canonical JSON.
func (r *Row) Fingerprint() []byte { return slices.Clone(r.s.Fingerprint) }

// Payload returns the row's JSON as last sent or edited (canonical).
func (r *Row) Payload() []byte { return slices.Clone(r.s.Payload) }

// Reasons returns why the row is to fix.
func (r *Row) Reasons() []Reason { return cloneReasons(r.s.Reasons) }

// WaitingFor returns the parent the row waits for, if any.
func (r *Row) WaitingFor() *Ref { return cloneRef(r.s.WaitingFor) }

// Status returns where the row stands.
func (r *Row) Status() Status { return r.s.Status }

// RecordID returns the record a resolved row became.
func (r *Row) RecordID() string { return r.s.RecordID }

// ResolvedState returns how a resolved row landed.
func (r *Row) ResolvedState() Landed { return r.s.ResolvedState }

// DismissReason returns a dismissed row's reason.
func (r *Row) DismissReason() string { return r.s.DismissReason }

// DismissedBy returns who dismissed the row.
func (r *Row) DismissedBy() importlog.Actor { return r.s.DismissedBy }

// CreatedBy returns who held the row.
func (r *Row) CreatedBy() importlog.Actor { return r.s.CreatedBy }

// EditedBy returns who last edited the row's payload (zero when never edited).
func (r *Row) EditedBy() importlog.Actor { return r.s.EditedBy }

// EditedAt returns when the row's payload was last edited (zero when never edited).
func (r *Row) EditedAt() time.Time { return r.s.EditedAt }

// CreatedAt returns when the row was first held.
func (r *Row) CreatedAt() time.Time { return r.s.CreatedAt }

// UpdatedAt returns when the row last changed.
func (r *Row) UpdatedAt() time.Time { return r.s.UpdatedAt }

// Version returns the stored version.
func (r *Row) Version() int { return r.s.Version }
