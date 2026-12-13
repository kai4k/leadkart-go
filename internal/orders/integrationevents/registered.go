package integrationevents

import (
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
)

// CustomerAccountsRegisteredV1 — customer accounts were made, one event per transaction whatever the
// path (design 2026-12-12 §4.8): an import chunk's accounts, or the one a person's first change of a
// customer's terms makes. Source is `manual` or `import`; ImportID names the import (zero for
// manual). Wire alias: `orders.customer_accounts_registered.v1`. Tenant-scoped.
type CustomerAccountsRegisteredV1 struct {
	TenantIDClaim uuid.UUID                       `json:"tenant_id"`
	Source        string                          `json:"source"`
	ImportID      uuid.UUID                       `json:"import_id,omitzero"`
	Items         []CustomerAccountRegisteredItem `json:"items"`
	OccurredAtUTC time.Time                       `json:"occurred_at_utc"`
}

// CustomerAccountRegisteredItem is one account of [CustomerAccountsRegisteredV1].
type CustomerAccountRegisteredItem struct {
	LeadID string `json:"lead_id"`
}

// TopicCustomerAccountsRegisteredV1 is the canonical wire alias.
const TopicCustomerAccountsRegisteredV1 = "orders.customer_accounts_registered.v1"

// Topic returns the canonical wire alias.
func (CustomerAccountsRegisteredV1) Topic() string { return TopicCustomerAccountsRegisteredV1 }

// OccurredAt returns when the accounts were made.
func (e CustomerAccountsRegisteredV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CustomerAccountsRegisteredV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = CustomerAccountsRegisteredV1{}
	_              = register(CustomerAccountsRegisteredV1{})
)

// ErrNothingRegistered is a batch of no registered events: there is nothing to publish.
var ErrNothingRegistered = errors.New("orders integrationevents: no registered events")

// CustomerAccountsRegistered is the one batched event of the accounts a transaction made, from the
// domain events their factories recorded; at is when they were made. All of one source and import.
func CustomerAccountsRegistered(rs []customeraccount.Registered, at time.Time) (CustomerAccountsRegisteredV1, error) {
	if len(rs) == 0 {
		return CustomerAccountsRegisteredV1{}, ErrNothingRegistered
	}
	tid, err := parseUUID("tenant_id", rs[0].TenantID.String())
	if err != nil {
		return CustomerAccountsRegisteredV1{}, err
	}
	e := CustomerAccountsRegisteredV1{
		TenantIDClaim: tid, Source: string(rs[0].Source), ImportID: rs[0].Origin.ImportID,
		Items: make([]CustomerAccountRegisteredItem, 0, len(rs)), OccurredAtUTC: at.UTC(),
	}
	for _, r := range rs {
		e.Items = append(e.Items, CustomerAccountRegisteredItem{LeadID: r.LeadID})
	}
	return e, nil
}
