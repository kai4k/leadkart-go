package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// OwnerMemberReader is what the owner directory reads of a company's members: who holds a mobile (current
// members only, on the partial unique index), who signs in with an email, and members by id.
type OwnerMemberReader interface {
	ListCurrentByMobiles(ctx context.Context, tenantID tenancy.ID, mobiles []string) (map[string]membership.MobileHolder, error)
	ListByEmails(ctx context.Context, tenantID tenancy.ID, es []email.Address) ([]membership.MemberByEmail, error)
	GetByIDs(ctx context.Context, tenantID tenancy.ID, ids []memberid.ID) ([]*membership.Membership, error)
}

// OwnerKeys are the keys a member holds that an import names an owner by: their mobile (E.164) and their
// sign-in email (lower case); either may be empty.
type OwnerKeys struct {
	Mobile string
	Email  string
}

// OwnerMatches are the current members holding owner keys, by mobile and by email.
type OwnerMatches struct {
	ByMobile map[string]memberid.ID
	ByEmail  map[string]memberid.ID
}

// CurrentMembersByOwnerKeysQuery asks which current member of TenantID holds each of Mobiles (E.164) and
// signs in with each of Emails.
type CurrentMembersByOwnerKeysQuery struct {
	TenantID tenancy.ID
	Mobiles  []string
	Emails   []string
}

// CurrentMembersByOwnerKeysHandler serves CRM the owner match of imported customers (lane OW): which current
// member (not Left) holds an owner mobile or signs in with an owner email. Another company never answers.
// Only an admin-set mobile names an owner (lane OW round 1, review I-2): a number the member set themself
// is no key. Every sign-in email is set or approved by someone other than the member (an admin edit refuses
// the member themself; a change request is decided by another), so every address is one.
type CurrentMembersByOwnerKeysHandler struct{ members OwnerMemberReader }

// NewCurrentMembersByOwnerKeysHandler wires the handler.
func NewCurrentMembersByOwnerKeysHandler(m OwnerMemberReader) CurrentMembersByOwnerKeysHandler {
	if m == nil {
		panic("query: NewCurrentMembersByOwnerKeysHandler members required")
	}
	return CurrentMembersByOwnerKeysHandler{members: m}
}

// Handle answers the holder of each key that has one, keyed as stored (E.164; the lower-case address). A
// key that is no mobile or no address names nobody and is never asked.
func (h CurrentMembersByOwnerKeysHandler) Handle(ctx context.Context, q CurrentMembersByOwnerKeysQuery) (OwnerMatches, error) {
	out := OwnerMatches{ByMobile: map[string]memberid.ID{}, ByEmail: map[string]memberid.ID{}}
	if q.TenantID.IsZero() {
		return out, errors.New("current_members_by_owner_keys: tenant id required")
	}
	mobiles := make([]string, 0, len(q.Mobiles))
	for _, m := range q.Mobiles {
		if parsed, err := membership.ParseMobile(m); err == nil && parsed != "" && parsed == m {
			mobiles = append(mobiles, m)
		}
	}
	if len(mobiles) > 0 {
		byMobile, err := h.members.ListCurrentByMobiles(ctx, q.TenantID, mobiles)
		if err != nil {
			return out, fmt.Errorf("current_members_by_owner_keys: mobiles: %w", err)
		}
		for mobile, holder := range byMobile {
			if holder.SetByAdmin {
				out.ByMobile[mobile] = holder.ID
			}
		}
	}
	addrs := make([]email.Address, 0, len(q.Emails))
	for _, e := range q.Emails {
		if a, err := email.New(e); err == nil {
			addrs = append(addrs, a)
		}
	}
	if len(addrs) == 0 {
		return out, nil
	}
	byEmail, err := h.members.ListByEmails(ctx, q.TenantID, addrs)
	if err != nil {
		return out, fmt.Errorf("current_members_by_owner_keys: emails: %w", err)
	}
	for _, m := range byEmail {
		if m.Membership.Status() != membership.StatusLeft {
			out.ByEmail[m.Email.String()] = m.Membership.ID()
		}
	}
	return out, nil
}

// OwnerKeysOfMembersQuery asks which owner keys each of Members (of TenantID) holds.
type OwnerKeysOfMembersQuery struct {
	TenantID tenancy.ID
	Members  []memberid.ID
}

// OwnerKeysOfMembersHandler serves CRM the keys of members who just joined or changed their profile (lane
// OW), read now (never from the event that named them): a member who left holds none, and a mobile is a
// key only when admin-set.
type OwnerKeysOfMembersHandler struct {
	members OwnerMemberReader
	persons PersonBatchReader
}

// NewOwnerKeysOfMembersHandler wires the handler.
func NewOwnerKeysOfMembersHandler(m OwnerMemberReader, p PersonBatchReader) OwnerKeysOfMembersHandler {
	if m == nil || p == nil {
		panic("query: NewOwnerKeysOfMembersHandler members and persons required")
	}
	return OwnerKeysOfMembersHandler{members: m, persons: p}
}

// Handle answers the keys of each current member among Members; a member of another company, one who
// left, or one unknown is absent.
func (h OwnerKeysOfMembersHandler) Handle(ctx context.Context, q OwnerKeysOfMembersQuery) (map[memberid.ID]OwnerKeys, error) {
	out := map[memberid.ID]OwnerKeys{}
	if q.TenantID.IsZero() {
		return out, errors.New("owner_keys_of_members: tenant id required")
	}
	if len(q.Members) == 0 {
		return out, nil
	}
	ms, err := h.members.GetByIDs(ctx, q.TenantID, q.Members)
	if err != nil {
		return out, fmt.Errorf("owner_keys_of_members: members: %w", err)
	}
	current := make([]*membership.Membership, 0, len(ms))
	pids := make([]person.ID, 0, len(ms))
	for _, m := range ms {
		if m.TenantID() == q.TenantID && m.Status() != membership.StatusLeft {
			current = append(current, m)
			pids = append(pids, m.PersonID())
		}
	}
	if len(current) == 0 {
		return out, nil
	}
	ps, err := h.persons.GetByIDs(ctx, pids)
	if err != nil {
		return out, fmt.Errorf("owner_keys_of_members: persons: %w", err)
	}
	for _, m := range current {
		k := OwnerKeys{}
		if m.MobileSetByAdmin() {
			k.Mobile = m.Mobile()
		}
		if p, ok := ps[m.PersonID()]; ok {
			k.Email = p.Email().String()
		}
		out[m.ID()] = k
	}
	return out, nil
}

// PersonMembershipReader is what the person's memberships are read from: every company, any status (the
// platform-scoped read).
type PersonMembershipReader interface {
	ListAllForPerson(ctx context.Context, personID person.ID) ([]*membership.Membership, error)
}

// CurrentMembershipsOfPersonQuery asks which companies PersonID is a current member of.
type CurrentMembershipsOfPersonQuery struct {
	PersonID person.ID
}

// CurrentMembershipsOfPersonHandler serves CRM the companies a person is a current member (not Left) of, by
// membership (lane OW round 1): LeadKart staff changing a person's sign-in email re-addresses them in every
// company, and each company's waiting customers are claimed by that membership.
type CurrentMembershipsOfPersonHandler struct{ members PersonMembershipReader }

// NewCurrentMembershipsOfPersonHandler wires the handler.
func NewCurrentMembershipsOfPersonHandler(m PersonMembershipReader) CurrentMembershipsOfPersonHandler {
	if m == nil {
		panic("query: NewCurrentMembershipsOfPersonHandler members required")
	}
	return CurrentMembershipsOfPersonHandler{members: m}
}

// Handle answers the person's current memberships by company; a person in no company answers none.
func (h CurrentMembershipsOfPersonHandler) Handle(ctx context.Context, q CurrentMembershipsOfPersonQuery) (map[tenancy.ID][]memberid.ID, error) {
	if q.PersonID.IsZero() {
		return nil, errors.New("current_memberships_of_person: person id required")
	}
	ms, err := h.members.ListAllForPerson(ctx, q.PersonID)
	if err != nil {
		return nil, fmt.Errorf("current_memberships_of_person: %w", err)
	}
	out := map[tenancy.ID][]memberid.ID{}
	for _, m := range ms {
		if m.PersonID() == q.PersonID && m.Status() != membership.StatusLeft {
			out[m.TenantID()] = append(out[m.TenantID()], m.ID())
		}
	}
	return out, nil
}
