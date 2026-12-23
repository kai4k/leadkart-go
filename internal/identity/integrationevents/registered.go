package integrationevents

import (
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

// MembersRegisteredSourceImport is the Source of a registration that came from a bulk import.
const MembersRegisteredSourceImport = string(membership.SourceImport)

// MembersRegisteredV1 — members joined a company, one event per source, import and creator in a
// transaction whatever the path (design 2026-12-12 §4.8): a manual add carries one item, a team
// import chunk its N. Source is `manual` or `import`; ImportID names the import (zero for manual).
// ReportsToActive is the fact at registration that the manager was an Active member then: the
// subscriber that tells managers of their new reports reads it, never the manager's status now.
// CreatedByMembershipID is the member who made them (zero, so absent, on a system path); the subscriber that tells managers
// of their new reports skips a manager who added their own report.
// Wire alias: `identity.members_registered.v1`. Tenant-scoped.
type MembersRegisteredV1 struct {
	TenantIDClaim         uuid.UUID              `json:"tenant_id"`
	Source                string                 `json:"source"`
	ImportID              uuid.UUID              `json:"import_id,omitzero"`
	CreatedByMembershipID uuid.UUID              `json:"created_by_membership_id,omitzero"`
	Items                 []MemberRegisteredItem `json:"items"`
	OccurredAtUTC         time.Time              `json:"occurred_at_utc"`
}

// MemberRegisteredItem is one member of [MembersRegisteredV1] (a field, not an event).
type MemberRegisteredItem struct {
	MembershipID    uuid.UUID `json:"membership_id"`
	PersonID        uuid.UUID `json:"person_id"`
	ReportsTo       uuid.UUID `json:"reports_to,omitzero"`
	ReportsToActive bool      `json:"reports_to_active"`
}

// Topic returns the canonical wire alias.
func (MembersRegisteredV1) Topic() string { return "identity.members_registered.v1" }

// OccurredAt returns when the members joined.
func (e MembersRegisteredV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e MembersRegisteredV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = MembersRegisteredV1{}
	_              = register(MembersRegisteredV1{})
)

// ErrNothingRegistered is a batch of no registered events: there is nothing to publish.
var ErrNothingRegistered = errors.New("identity integrationevents: no registered events")

// MembersRegistered is the batched events of the members a transaction made, from the domain events
// their factories recorded: one per (tenant, source, import, creator) in the order first seen (a drain holds
// one in practice; a mixed one is never merged across sources).
func MembersRegistered(rs []membership.Registered) ([]MembersRegisteredV1, error) {
	if len(rs) == 0 {
		return nil, ErrNothingRegistered
	}
	type key struct{ tenant, source, importID, createdBy string }
	var out []MembersRegisteredV1
	at := map[key]int{}
	for _, r := range rs {
		k := key{r.TenantID.String(), string(r.Source), r.ImportID, r.CreatedBy.String()}
		i, ok := at[k]
		if !ok {
			i = len(out)
			at[k] = i
			e := MembersRegisteredV1{TenantIDClaim: mustParseUUID(k.tenant), Source: k.source, OccurredAtUTC: r.At.UTC()}
			if r.ImportID != "" {
				e.ImportID = mustParseUUID(r.ImportID)
			}
			if !r.CreatedBy.IsZero() {
				e.CreatedByMembershipID = mustParseUUID(k.createdBy)
			}
			out = append(out, e)
		}
		item := MemberRegisteredItem{MembershipID: mustParseUUID(r.MembershipID.String()), PersonID: mustParseUUID(r.PersonID.String()), ReportsToActive: r.ReportsToActive}
		if !r.ReportsTo.IsZero() {
			item.ReportsTo = mustParseUUID(r.ReportsTo.String())
		}
		out[i].Items = append(out[i].Items, item)
		out[i].OccurredAtUTC = latest(out[i].OccurredAtUTC, r.At.UTC())
	}
	return slices.Clip(out), nil
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
