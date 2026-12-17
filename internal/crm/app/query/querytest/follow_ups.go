// Package querytest builds the CRM query handlers over in-memory fakes, for the tests of the layers above.
package querytest

import (
	"slices"
	"strings"

	"context"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// FollowUps is the follow-ups worklist over lister, naming leads from contacts (by lead id), finding none by
// name or phone, on a company whose business day is UTC, at the instant now.
func FollowUps(lister query.FollowUpLister, now time.Time, contacts map[string]leadcontact.Contact) query.ListFollowUpsHandler {
	return query.NewListFollowUpsHandler(lister, fakeContacts(contacts), nil, nil, utcDay{}, func() time.Time { return now })
}

type fakeContacts map[string]leadcontact.Contact

func (c fakeContacts) Contacts(_ context.Context, _ tenancy.ID, ids []string) (map[string]leadcontact.Contact, error) {
	out := map[string]leadcontact.Contact{}
	for _, id := range ids {
		if v, ok := c[id]; ok {
			out[id] = v
		}
	}
	return out, nil
}

type utcDay struct{}

func (utcDay) OffsetMinutes(context.Context, tenant.ID) (int, error) { return 0, nil }

// Contacts names leads from contacts (by lead id).
func Contacts(contacts map[string]leadcontact.Contact) query.LeadContactReader {
	return fakeContacts(contacts)
}

// Team answers the subtree under each member from under (a member under no key has nobody under them).
func Team(under map[string][]string) query.TeamReader { return fakeTeam(under) }

type fakeTeam map[string][]string

func (f fakeTeam) Subtree(_ context.Context, _ tenancy.ID, member string) ([]hierarchy.Node, error) {
	var out []hierarchy.Node
	for _, id := range f[member] {
		out = append(out, hierarchy.Node{ID: id})
	}
	return out, nil
}

// Leads is a lead search over names (lead id to name), honouring the scope like the real one: a lead is found when
// its name starts with the text and (the scope being nil) or (its assignee is in the scope). assignee gives a
// lead's assignee ("" is the pool, which a scope names by crmlead.UnassignedPool).
type Leads struct {
	Names    map[string]string
	Assignee map[string]string
}

var _ query.LeadSearcher = Leads{}

// FindByName satisfies [query.LeadSearcher].
func (l Leads) FindByName(_ context.Context, _ tenancy.ID, text string, scope []string, limit int) ([]string, error) {
	return l.find(scope, limit, func(id string) bool { return strings.HasPrefix(strings.ToLower(l.Names[id]), strings.ToLower(text)) }), nil
}

// FindByPhone satisfies [query.LeadSearcher]; the fake has no numbers, so it finds nothing.
func (l Leads) FindByPhone(context.Context, tenancy.ID, string, []string, int) ([]string, error) {
	return []string{}, nil
}

func (l Leads) find(scope []string, limit int, match func(string) bool) []string {
	out := []string{}
	for id := range l.Names {
		if !match(id) {
			continue
		}
		a := l.Assignee[id]
		if scope != nil && !slices.Contains(scope, a) && !(a == "" && slices.Contains(scope, crmlead.UnassignedPool)) {
			continue
		}
		out = append(out, id)
	}
	slices.Sort(out)
	return out[:min(len(out), limit)]
}

// FollowUpsWith is [FollowUps] with a lead search and a team reader.
func FollowUpsWith(lister query.FollowUpLister, now time.Time, contacts map[string]leadcontact.Contact, search query.LeadSearcher, team query.TeamReader) query.ListFollowUpsHandler {
	return query.NewListFollowUpsHandler(lister, fakeContacts(contacts), search, team, utcDay{}, func() time.Time { return now })
}
