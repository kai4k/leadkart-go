package integrationevents

import (
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
)

// OpeningReceivablesPostedV1 — opening receivables were posted, one event per transaction (design
// 2026-12-12 §4.8): an import chunk's entries. Source is `manual` or `import`; ImportID names the
// import. Wire alias: `orders.opening_receivables_posted.v1`. Tenant-scoped.
type OpeningReceivablesPostedV1 struct {
	TenantIDClaim uuid.UUID                     `json:"tenant_id"`
	Source        string                        `json:"source"`
	ImportID      uuid.UUID                     `json:"import_id,omitzero"`
	Items         []OpeningReceivablePostedItem `json:"items"`
	OccurredAtUTC time.Time                     `json:"occurred_at_utc"`
}

// OpeningReceivablePostedItem is one entry of [OpeningReceivablesPostedV1].
type OpeningReceivablePostedItem struct {
	ReceivableID string `json:"receivable_id"`
	LeadID       string `json:"lead_id"`
	OpenPaise    int64  `json:"open_paise"`
}

// TopicOpeningReceivablesPostedV1 is the canonical wire alias.
const TopicOpeningReceivablesPostedV1 = "orders.opening_receivables_posted.v1"

// Topic returns the canonical wire alias.
func (OpeningReceivablesPostedV1) Topic() string { return TopicOpeningReceivablesPostedV1 }

// OccurredAt returns when the entries were posted.
func (e OpeningReceivablesPostedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e OpeningReceivablesPostedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = OpeningReceivablesPostedV1{}
	_              = register(OpeningReceivablesPostedV1{})
)

// OpeningReceivablesPosted is the one batched event of the entries a transaction posted, from the
// domain events their factories recorded; at is when they were posted.
func OpeningReceivablesPosted(rs []openingreceivable.Registered, at time.Time) (OpeningReceivablesPostedV1, error) {
	if len(rs) == 0 {
		return OpeningReceivablesPostedV1{}, ErrNothingRegistered
	}
	tid, err := parseUUID("tenant_id", rs[0].TenantID.String())
	if err != nil {
		return OpeningReceivablesPostedV1{}, err
	}
	e := OpeningReceivablesPostedV1{
		TenantIDClaim: tid, Source: string(rs[0].Source), ImportID: rs[0].Origin.ImportID,
		Items: make([]OpeningReceivablePostedItem, 0, len(rs)), OccurredAtUTC: at.UTC(),
	}
	for _, r := range rs {
		e.Items = append(e.Items, OpeningReceivablePostedItem{ReceivableID: r.ReceivableID.String(), LeadID: r.LeadID, OpenPaise: r.OpenPaise})
	}
	return e, nil
}

// OpeningReceivableCancelledV1 — an opening receivable entered wrong was cancelled: its open amount no longer
// counts. Wire alias `orders.opening_receivable_cancelled.v1`. Tenant-scoped.
type OpeningReceivableCancelledV1 struct {
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	ReceivableID  string    `json:"receivable_id"`
	LeadID        string    `json:"lead_id"`
	OpenPaise     int64     `json:"open_paise"`
	Reason        string    `json:"reason"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// TopicOpeningReceivableCancelledV1 is the canonical wire alias.
const TopicOpeningReceivableCancelledV1 = "orders.opening_receivable_cancelled.v1"

// Topic returns the canonical wire alias.
func (OpeningReceivableCancelledV1) Topic() string { return TopicOpeningReceivableCancelledV1 }

// OccurredAt returns when the entry was cancelled.
func (e OpeningReceivableCancelledV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e OpeningReceivableCancelledV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = OpeningReceivableCancelledV1{}
	_              = register(OpeningReceivableCancelledV1{})
)

// OpeningReceivableCancelled is the event of a recorded cancel.
func OpeningReceivableCancelled(c openingreceivable.Cancelled) (OpeningReceivableCancelledV1, error) {
	tid, err := parseUUID("tenant_id", c.TenantID.String())
	if err != nil {
		return OpeningReceivableCancelledV1{}, err
	}
	return OpeningReceivableCancelledV1{TenantIDClaim: tid, ReceivableID: c.ReceivableID.String(), LeadID: c.LeadID,
		OpenPaise: c.OpenPaise, Reason: c.Reason, OccurredAtUTC: c.At.UTC()}, nil
}
