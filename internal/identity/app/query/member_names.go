package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// MaxMemberNames is how many ids one GET /api/v1/users/names call resolves.
const MaxMemberNames = 100

// ErrNoMemberIDs is returned for a call that names no id.
var ErrNoMemberIDs = errors.New("member names: at least one id required")

// ErrTooManyMemberIDs is returned for a call naming more than [MaxMemberNames] ids.
var ErrTooManyMemberIDs = errors.New("member names: too many ids")

// MemberName is what attribution needs of a member and nothing else (ADR 0076 V11): no email, no
// phone, no person id, no designation, no roles.
type MemberName struct {
	ID          string
	DisplayName string
	// Status is the member's status: active, inactive or left. A name resolves for good, whatever it is.
	Status string
}

// MemberNameReader is the consumer-side port of the lookup: the members of ONE tenant among ids,
// any status, in no particular order; an id with no member in the tenant is absent.
type MemberNameReader interface {
	NamesOf(ctx context.Context, tenantID tenant.ID, ids []membership.ID) ([]MemberName, error)
}

// ResolveMemberNamesQuery asks for the display names of up to [MaxMemberNames] members.
type ResolveMemberNamesQuery struct {
	TenantID tenant.ID
	IDs      []membership.ID
}

// ResolveMemberNamesHandler resolves names for attribution: an actor stamp on a lead, a quotation,
// a history row. A name resolves for good: a member who has left still has theirs (ADR 0076 L3).
type ResolveMemberNamesHandler struct{ reader MemberNameReader }

// NewResolveMemberNamesHandler wires the handler.
func NewResolveMemberNamesHandler(r MemberNameReader) ResolveMemberNamesHandler {
	if r == nil {
		panic("query: NewResolveMemberNamesHandler reader required")
	}
	return ResolveMemberNamesHandler{reader: r}
}

// Handle returns the names in the order the ids were asked, each member once. An id that is
// unknown, or belongs to another company, is left out: the answer never says which ids exist
// elsewhere. The route's gate (a member who can read any record) is the port's job.
func (h ResolveMemberNamesHandler) Handle(ctx context.Context, q ResolveMemberNamesQuery) ([]MemberName, error) {
	if q.TenantID.IsZero() {
		return nil, errors.New("member_names: tenant id required")
	}
	switch {
	case len(q.IDs) == 0:
		return nil, ErrNoMemberIDs
	case len(q.IDs) > MaxMemberNames:
		return nil, ErrTooManyMemberIDs
	}
	asked := make([]membership.ID, 0, len(q.IDs))
	seen := make(map[membership.ID]struct{}, len(q.IDs))
	for _, id := range q.IDs {
		if _, dup := seen[id]; !dup {
			seen[id] = struct{}{}
			asked = append(asked, id)
		}
	}
	found, err := h.reader.NamesOf(ctx, q.TenantID, asked)
	if err != nil {
		return nil, fmt.Errorf("member_names: %w", err)
	}
	byID := make(map[string]MemberName, len(found))
	for _, n := range found {
		byID[n.ID] = n
	}
	out := make([]MemberName, 0, len(found))
	for _, id := range asked {
		if n, ok := byID[string(id)]; ok {
			out = append(out, n)
		}
	}
	return out, nil
}
