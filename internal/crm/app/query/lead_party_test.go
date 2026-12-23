package query_test

import (
	"context"
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/stretchr/testify/require"
	"testing"
)

const readersTenant = tenancy.ID("01923400-0000-7000-8000-aaaaaaaa0001")

// leadRows is a read model over a few leads: lead id to assignee ("" unassigned) and to party.
type leadRows struct {
	assignee map[string]string
	party    map[string]query.LeadParty
	keys     map[string]string
	asked    []string
	err      error
}

func (r *leadRows) AssigneeOf(_ context.Context, _ tenancy.ID, id crmlead.ID) (string, error) {
	a, ok := r.assignee[id.String()]
	if !ok {
		return "", query.ErrLeadNotFound
	}
	return a, r.err
}

func (r *leadRows) LeadParty(_ context.Context, _ tenancy.ID, id crmlead.ID) (query.LeadParty, error) {
	p, ok := r.party[id.String()]
	if !ok {
		return query.LeadParty{}, query.ErrLeadNotFound
	}
	return p, r.err
}

func (r *leadRows) IDsAssignedTo(_ context.Context, _ tenancy.ID, members []string) ([]string, error) {
	var out []string
	for id, a := range r.assignee {
		for _, m := range members {
			if a == m {
				out = append(out, id)
			}
		}
	}
	return out, r.err
}

func (r *leadRows) LeadIDsBySourceKeys(_ context.Context, _ tenancy.ID, keys []string) (map[string]string, error) {
	r.asked = keys
	out := map[string]string{}
	for _, k := range keys {
		if id, ok := r.keys[k]; ok {
			out[k] = id
		}
	}
	return out, r.err
}

func (r *leadRows) Holding(_ context.Context, _ tenancy.ID, members []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, m := range members {
		for _, a := range r.assignee {
			if a == m {
				out[m] = true
			}
		}
	}
	return out, r.err
}

// An unassigned lead and a lead the company does not have both answer "no owner".
func TestLeadOwner_UnassignedIsNotFound(t *testing.T) {
	t.Parallel()
	rows := &leadRows{assignee: map[string]string{"L1": "01923400-0000-7000-8000-cccccccc00a1", "L2": ""}}
	h := query.NewLeadOwnerHandler(rows)
	for _, tc := range []struct {
		lead  crmlead.ID
		owner string
		found bool
	}{{"L1", "01923400-0000-7000-8000-cccccccc00a1", true}, {"L2", "", false}, {"L3", "", false}} {
		v, err := h.Handle(t.Context(), query.LeadOwnerQuery{TenantID: readersTenant, LeadID: tc.lead})
		require.NoError(t, err)
		require.Equal(t, tc.found, v.Found, tc.lead)
		require.Equal(t, tc.owner, v.Owner.String(), tc.lead)
	}
	_, err := h.Handle(t.Context(), query.LeadOwnerQuery{TenantID: readersTenant})
	require.Error(t, err, "a query names its lead")
}

// A lead with no state answers a blank state code, not a refusal; a lead the company does not have is not found.
func TestLeadParty_NoStateAnswersBlank(t *testing.T) {
	t.Parallel()
	rows := &leadRows{party: map[string]query.LeadParty{"L1": {Name: "Sharma Medicals"}, "L2": {Name: "Gupta Pharma", StateCode: "08"}}}
	h := query.NewLeadPartyHandler(rows)

	p, err := h.Handle(t.Context(), query.LeadPartyQuery{TenantID: readersTenant, LeadID: "L1"})
	require.NoError(t, err)
	require.Equal(t, query.LeadPartyView{LeadParty: query.LeadParty{Name: "Sharma Medicals"}, Found: true}, p)

	p, err = h.Handle(t.Context(), query.LeadPartyQuery{TenantID: readersTenant, LeadID: "L2"})
	require.NoError(t, err)
	require.True(t, p.Found)
	require.Equal(t, "08", p.StateCode)

	p, err = h.Handle(t.Context(), query.LeadPartyQuery{TenantID: readersTenant, LeadID: "L9"})
	require.NoError(t, err)
	require.False(t, p.Found)
}

// A lead that does not exist is not found, which differs from an unassigned lead (found, no assignee): nobody's
// scope covers the first.
func TestLeadAssignments_AssigneeOfAMissingLead(t *testing.T) {
	t.Parallel()
	rows := &leadRows{assignee: map[string]string{"L1": "M1", "L2": "M1", "L3": ""}}
	h := query.NewLeadAssignmentsHandler(rows)

	a, found, err := h.AssigneeOf(t.Context(), readersTenant, "L3")
	require.NoError(t, err)
	require.True(t, found)
	require.Empty(t, a)

	_, found, err = h.AssigneeOf(t.Context(), readersTenant, "L9")
	require.NoError(t, err)
	require.False(t, found)

	ids, err := h.Handle(t.Context(), query.LeadAssignmentsQuery{TenantID: readersTenant, Members: []string{"M1"}})
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"L1", "L2"}, ids)

	none, err := h.Handle(t.Context(), query.LeadAssignmentsQuery{TenantID: readersTenant})
	require.NoError(t, err)
	require.NotNil(t, none)
	require.Empty(t, none)

	rows.err = errors.New("db down")
	_, err = h.Handle(t.Context(), query.LeadAssignmentsQuery{TenantID: readersTenant, Members: []string{"M1"}})
	require.ErrorContains(t, err, "db down")
}

// Only the keys a customer of the company holds answer; a blank key is never asked of the reader.
func TestCustomersByKey_OnlyImportedCustomers(t *testing.T) {
	t.Parallel()
	rows := &leadRows{keys: map[string]string{"C1": "L1"}}
	h := query.NewCustomersByKeyHandler(rows)

	got, err := h.Handle(t.Context(), query.CustomersByKeyQuery{TenantID: readersTenant, Keys: []string{"C1", "C2", ""}})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"C1": "L1"}, got)
	require.Equal(t, []string{"C1", "C2"}, rows.asked)

	rows.asked = nil
	got, err = h.Handle(t.Context(), query.CustomersByKeyQuery{TenantID: readersTenant, Keys: []string{""}})
	require.NoError(t, err)
	require.Empty(t, got)
	require.Nil(t, rows.asked, "nothing asked, nothing read")
}

// A key no record can hold (U+0000: Postgres refuses it with 22021) is never asked of the reader.
func TestCustomersByKey_NeverAsksForAKeyNoRecordCanHold(t *testing.T) {
	t.Parallel()
	rows := &leadRows{keys: map[string]string{"C1": "L1"}}
	h := query.NewCustomersByKeyHandler(rows)

	got, err := h.Handle(t.Context(), query.CustomersByKeyQuery{TenantID: readersTenant, Keys: []string{"C1", "C\x002"}})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"C1": "L1"}, got)
	require.Equal(t, []string{"C1"}, rows.asked)
}

// Which of the members hold a lead now.
func TestLeadOwnersAmong_AreTheHolders(t *testing.T) {
	t.Parallel()
	h := query.NewLeadOwnersAmongHandler(&leadRows{assignee: map[string]string{"L1": "M1"}})
	got, err := h.Handle(t.Context(), query.LeadOwnersAmongQuery{TenantID: readersTenant, Members: []string{"M1", "M2"}})
	require.NoError(t, err)
	require.Equal(t, map[string]bool{"M1": true}, got)
}

// The whole billing block a document prints passes through the handler.
func TestLeadParty_AnswersTheBillingBlock(t *testing.T) {
	t.Parallel()
	want := query.LeadParty{
		Name: "Sharma Medicals", ContactPerson: "Ravi", PhoneE164: "+919876543210", Email: faketest.New(t).Email("a"),
		AddressLine1: "Shop 4", AddressLine2: "MG Road", City: "Pune", District: "Pune", StateCode: "27", Pincode: "411001",
		GSTIN: "27AAPFU0939F1ZV", PAN: "AAPFU0939F", DrugLicenceNumbers: "20B-1",
	}
	h := query.NewLeadPartyHandler(&leadRows{party: map[string]query.LeadParty{"L1": want}})

	got, err := h.Handle(t.Context(), query.LeadPartyQuery{TenantID: readersTenant, LeadID: "L1"})
	require.NoError(t, err)
	require.Equal(t, query.LeadPartyView{LeadParty: want, Found: true}, got)
}
