// Package exportrequest holds one member's ask for a file that a job builds (ADR 0094).
package exportrequest

import (
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

const (
	// MaxPending is how many exports one member may have waiting at a time.
	MaxPending = 10
	// TTL is how long a ready file can be downloaded.
	TTL = 24 * time.Hour
	// MaxFileBytes caps a stored file, which lives in Postgres; the row caps keep files far below it.
	MaxFileBytes = 32 << 20
)

// ErrNotFound is returned for a request that is missing or another member's.
var ErrNotFound = errors.New("exportrequest: not found")

var (
	// ErrPendingLimit is returned when a member already has MaxPending requests waiting.
	ErrPendingLimit = errors.New("exportrequest: too many pending exports")
	// ErrNotReady is returned when a pending or failed request is asked for its file.
	ErrNotReady = errors.New("exportrequest: file is not ready")
	// ErrExpired is returned once a ready file has outlived TTL.
	ErrExpired = errors.New("exportrequest: file has expired")
	// ErrFileTooLarge is returned for a built file over MaxFileBytes.
	ErrFileTooLarge = errors.New("exportrequest: file is too large")
	// ErrNotPending is returned when a finished request is finished again.
	ErrNotPending = errors.New("exportrequest: not pending")
	// ErrInvalid is returned when a request lacks a required part.
	ErrInvalid = errors.New("exportrequest: invalid")
)

// ID identifies an export request.
type ID string

func (id ID) String() string { return string(id) }

// Status is where a request stands.
type Status string

// The statuses of a request.
const (
	StatusPending Status = "pending"
	StatusReady   Status = "ready"
	StatusFailed  Status = "failed"
)

// Spec is what was asked for: the POST route, the export's name, the file format and the query
// string exactly as sent.
type Spec struct {
	Route  string
	Name   string
	Format string
	Query  string
}

// ExportRequest is one ask and, once the job has run, its file.
type ExportRequest struct {
	id           ID
	tenantID     tenancy.ID
	membershipID string
	spec         Spec
	claims       []byte
	status       Status
	rowCount     int
	fileName     string
	createdAt    time.Time
	readyAt      time.Time
	events       []Event
}

// New returns a pending request. claims are the requester's verified claims, never the token: the
// job reads them back to apply the requester's row scope.
func New(id ID, tenantID tenancy.ID, membershipID string, spec Spec, claims []byte, now time.Time) (*ExportRequest, error) {
	if id == "" || tenantID == "" || membershipID == "" || spec.Route == "" || spec.Name == "" || spec.Format == "" || len(claims) == 0 {
		return nil, fmt.Errorf("%w: id, tenant, member, route, name, format and claims are required", ErrInvalid)
	}
	r := &ExportRequest{
		id: id, tenantID: tenantID, membershipID: membershipID, spec: spec, claims: claims,
		status: StatusPending, createdAt: now,
	}
	r.events = append(r.events, RequestedEvent{ExportID: r.id, TenantID: tenantID, At: now})
	return r, nil
}

// Admit decides whether a new ask joins the member's pending requests: an identical one is answered
// with its id, and a member at MaxPending is refused.
func Admit(pending []*ExportRequest, r *ExportRequest) (existing ID, err error) {
	for _, p := range pending {
		if p.spec.Route == r.spec.Route && p.spec.Format == r.spec.Format && p.spec.Query == r.spec.Query {
			return p.id, nil
		}
	}
	if len(pending) >= MaxPending {
		return "", ErrPendingLimit
	}
	return "", nil
}

// MarkReady records the built file.
func (r *ExportRequest) MarkReady(fileName string, rows int, at time.Time) error {
	if r.status != StatusPending {
		return ErrNotPending
	}
	if fileName == "" || rows < 0 {
		return fmt.Errorf("%w: a ready file needs a name and a row count", ErrInvalid)
	}
	r.status, r.fileName, r.rowCount, r.readyAt = StatusReady, fileName, rows, at
	r.events = append(r.events, ReadyEvent{
		ExportID: r.id, TenantID: r.tenantID, MembershipID: r.membershipID, Name: r.spec.Name,
		Format: r.spec.Format, FileName: fileName, Rows: rows, At: at,
	})
	return nil
}

// MarkFailed gives the request up after the job's last attempt.
func (r *ExportRequest) MarkFailed(at time.Time) error {
	if r.status != StatusPending {
		return ErrNotPending
	}
	r.status = StatusFailed
	r.events = append(r.events, FailedEvent{
		ExportID: r.id, TenantID: r.tenantID, MembershipID: r.membershipID, Name: r.spec.Name,
		Format: r.spec.Format, At: at,
	})
	return nil
}

// VisibleTo reports whether the member is the requester, the only one who may see the request.
func (r *ExportRequest) VisibleTo(membershipID string) bool {
	return membershipID != "" && r.membershipID == membershipID
}

// Downloadable reports why the file cannot be served at now, or nil.
func (r *ExportRequest) Downloadable(now time.Time) error {
	if r.status != StatusReady {
		return ErrNotReady
	}
	if !now.Before(r.ExpiresAt()) {
		return ErrExpired
	}
	return nil
}

// ExpiresAt is when the file stops being served; zero until ready.
func (r *ExportRequest) ExpiresAt() time.Time {
	if r.readyAt.IsZero() {
		return time.Time{}
	}
	return r.readyAt.Add(TTL)
}

// PullEvents returns and clears the recorded domain events.
func (r *ExportRequest) PullEvents() []Event {
	out := r.events
	r.events = nil
	return out
}

// ID returns the request's id.
func (r *ExportRequest) ID() ID { return r.id }

// TenantID returns the owning company.
func (r *ExportRequest) TenantID() tenancy.ID { return r.tenantID }

// MembershipID returns the requester.
func (r *ExportRequest) MembershipID() string { return r.membershipID }

// Spec returns what was asked for.
func (r *ExportRequest) Spec() Spec { return r.spec }

// Claims returns the requester's verified claims.
func (r *ExportRequest) Claims() []byte { return r.claims }

// Status returns where the request stands.
func (r *ExportRequest) Status() Status { return r.status }

// RowCount returns the rows in the ready file.
func (r *ExportRequest) RowCount() int { return r.rowCount }

// FileName returns the ready file's download name.
func (r *ExportRequest) FileName() string { return r.fileName }

// CreatedAt returns when it was asked.
func (r *ExportRequest) CreatedAt() time.Time { return r.createdAt }

// ReadyAt returns when the file became ready; zero until then.
func (r *ExportRequest) ReadyAt() time.Time { return r.readyAt }

// Snapshot is the stored form of a request.
type Snapshot struct {
	ID           ID
	TenantID     tenancy.ID
	MembershipID string
	Spec         Spec
	Claims       []byte
	Status       Status
	RowCount     int
	FileName     string
	CreatedAt    time.Time
	ReadyAt      time.Time
}

// UnmarshalExportRequestFromDB rebuilds a stored request; it records no events.
func UnmarshalExportRequestFromDB(s Snapshot) *ExportRequest {
	return &ExportRequest{
		id: s.ID, tenantID: s.TenantID, membershipID: s.MembershipID, spec: s.Spec, claims: s.Claims,
		status: s.Status, rowCount: s.RowCount, fileName: s.FileName,
		createdAt: s.CreatedAt, readyAt: s.ReadyAt,
	}
}
