package tenant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/phone"
	"github.com/leadkart/leadkart-go/internal/common/postaladdress"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// bareTenant is a company created with only its name, slug and admin (spec: "A company can be created
// with only its name, slug and admin"): every statutory and contact field is missing.
func bareTenant(t *testing.T) *tenant.Tenant {
	t.Helper()
	tn, err := tenant.New(newID(t), mustSlug(t, "nemo-pharma"), "Nemo Pharma Pvt Ltd", "Nemo Pharma", mustEmail(t, "admin@nemo.example"), testNow)
	require.NoError(t, err)
	return tn
}

func TestTenant_MissingFields(t *testing.T) {
	t.Parallel()
	require.Equal(t, []string{"gstin", "state", "pan", "drug_licence", "phone", "address"},
		completeness.Fields(bareTenant(t).MissingFields(false)))
}

func TestTenant_MissingFieldsNameWhatTheyBlock(t *testing.T) {
	t.Parallel()
	gaps := bareTenant(t).MissingFields(false)
	require.Equal(t, completeness.GapOf(completeness.KindCompany, "gstin"), gaps[0], "invoicing needs the company GSTIN")
	require.Equal(t, completeness.GapOf(completeness.KindCompany, "state"), gaps[1], "invoicing needs the company state")
}

func TestTenant_CompleteCompanyHasNoGaps(t *testing.T) {
	t.Parallel()
	tn := bareTenant(t)
	s, err := tenant.NewStatutory(mustGST(t, "29ABCPE1234F1Z5"), mustPAN(t, "ABCPE1234F"))
	require.NoError(t, err)
	require.NoError(t, tn.UpdateStatutory(s, testNow))
	p, err := phone.New("+919876543210")
	require.NoError(t, err)
	a, err := postaladdress.New("123 MG Road", "Bangalore", "Bangalore Urban", "Karnataka", "29", "560001")
	require.NoError(t, err)
	require.NoError(t, tn.UpdateAdminContact(tenant.NewAdminContact(p, a), testNow))
	require.Empty(t, tn.MissingFields(true))
	require.Equal(t, []string{"drug_licence"}, completeness.Fields(tn.MissingFields(false)))
}

func TestTenant_AnAddressWithoutAStateCodeMissesTheState(t *testing.T) {
	t.Parallel()
	tn := bareTenant(t)
	a, err := postaladdress.New("123 MG Road", "Bangalore", "", "Karnataka", "", "560001")
	require.NoError(t, err)
	require.NoError(t, tn.UpdateAdminContact(tenant.NewAdminContact(phone.Number{}, a), testNow))
	require.Equal(t, []string{"gstin", "state", "pan", "drug_licence", "phone"}, completeness.Fields(tn.MissingFields(false)))
}
