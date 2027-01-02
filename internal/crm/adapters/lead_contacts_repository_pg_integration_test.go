//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared test database.
// arch-test:no-synctest — a real Postgres can't be virtualised by synctest.

package adapters_test

import (
	"strconv"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/contactperson"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// The list reads every contact of a lead, so a lead takes no more than it can show.
//
// SQL-contract: LockCrmLeadForContacts, CountLeadContacts, InsertLeadContact, ListLeadContacts.
func TestLeadContacts_ALeadTakesNoMoreThanItsListShows(t *testing.T) {
	t.Parallel()
	pool := crmRepoFixture(t)
	tx := pg.NewTransactor(pool)
	leads, contacts := adapters.NewCrmLeadRepository(pool, tx), adapters.NewLeadContactRepository(pool, tx)
	ctx := t.Context()
	tid := tenancy.ID(ids.NewV7().String())
	lead := waitingCustomer(t, tid, "Firm", "+919876500201", uuid.NewString(), crmlead.OwnerKeys{Email: "rep@owner.test"})
	require.NoError(t, leads.AddMany(ctx, tid, []*crmlead.CrmLead{lead}))
	add := func(i int) error {
		c, err := contactperson.New(contactperson.ID(ids.NewV7().String()), tid, lead.ID(), contactperson.Details{Name: "P" + strconv.Itoa(i)}, importedAt)
		require.NoError(t, err)
		return contacts.Add(ctx, c)
	}
	for i := range contactperson.MaxPerLead {
		require.NoError(t, add(i))
	}
	require.ErrorIs(t, add(contactperson.MaxPerLead), contactperson.ErrInvalid)
	got, err := contacts.ListByLead(ctx, tid, lead.ID())
	require.NoError(t, err)
	require.Len(t, got, contactperson.MaxPerLead)
}
