// Package querytest builds the CRM query handlers over in-memory fakes, for the tests of the layers above.
package querytest

import (
	"context"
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
