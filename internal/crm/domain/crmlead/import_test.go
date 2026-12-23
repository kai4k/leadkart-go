package crmlead_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

var importNow = time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)

// anOrigin is the origin of a customer some import landed under the key C1.
func anOrigin() bulkimport.Origin { return bulkimport.Origin{ImportID: uuid.New(), SourceKey: "C1"} }

func imported(t *testing.T, p crmlead.Profile) *crmlead.CrmLead {
	t.Helper()
	l, err := crmlead.NewImported(crmlead.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String()), p,
		anOrigin(), ids.NewV7().String(), uuid.Nil, importNow)
	require.NoError(t, err)
	return l
}

func TestNewImported_CustomerWithoutPhone(t *testing.T) {
	t.Parallel()
	origin, actor := anOrigin(), ids.NewV7().String()
	l, err := crmlead.NewImported(crmlead.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String()),
		crmlead.Profile{ContactName: "Sharma Medicals"}, origin, actor, uuid.Nil, importNow)
	require.NoError(t, err)
	require.Equal(t, crmlead.SourceImported, l.Source())
	require.Equal(t, crmlead.StageConverted, l.Stage())
	require.Len(t, l.PullEvents(), 1, "an import records Registered, which the adapter batches into one integration event per chunk")
	require.Equal(t, []string{"phone", "pincode", "address", "state_code", "owner"}, completeness.Fields(l.MissingFields()))
	require.Equal(t, origin.ImportID.String(), l.ImportID())
	require.Equal(t, origin, *l.Origin())
	require.Equal(t, importNow, l.ConvertedAt())
	require.Equal(t, actor, l.ConvertedByMembershipID())
	require.Equal(t, actor, l.CreatedByMembershipID())
}

func TestNewImported_CompleteCustomerHasNoGaps(t *testing.T) {
	t.Parallel()
	l := imported(t, crmlead.Profile{ContactName: "Sharma Medicals", PhoneE164: "+919876543210", Pincode: "411001",
		StateCode: "27", AddressLine1: "Shop 4, MG Road"})
	require.Equal(t, []string{"owner"}, completeness.Fields(l.MissingFields()), "nobody owns it yet")
	require.NoError(t, l.Assign(ids.NewV7().String(), ids.NewV7().String(), "", importNow))
	require.Empty(t, l.MissingFields())
}

func TestNewImported_APhoneThatIsPresentIsChecked(t *testing.T) {
	t.Parallel()
	_, err := crmlead.NewImported(crmlead.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String()),
		crmlead.Profile{ContactName: "Sharma Medicals", PhoneE164: "98765"}, anOrigin(), ids.NewV7().String(), uuid.Nil, importNow)
	require.ErrorIs(t, err, crmlead.ErrPhoneInvalid)
}

func TestNewImported_NeedsTheImportAndExactlyOneAuthor(t *testing.T) {
	t.Parallel()
	id, tid := crmlead.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String())
	p := crmlead.Profile{ContactName: "Sharma Medicals"}
	_, err := crmlead.NewImported(id, tid, p, bulkimport.Origin{SourceKey: "C1"}, ids.NewV7().String(), uuid.Nil, importNow)
	require.ErrorIs(t, err, crmlead.ErrInvalid, "the import id is required")
	_, err = crmlead.NewImported(id, tid, p, bulkimport.Origin{ImportID: uuid.New()}, ids.NewV7().String(), uuid.Nil, importNow)
	require.ErrorIs(t, err, crmlead.ErrInvalid, "the source key is required")

	operator := uuid.New()
	l, err := crmlead.NewImported(id, tid, p, anOrigin(), "", operator, importNow)
	require.NoError(t, err, "LeadKart staff import inside operator scope (H1)")
	require.Equal(t, operator, l.OperatorPersonID())
	require.Empty(t, l.CreatedByMembershipID())
	require.Empty(t, l.ConvertedByMembershipID())

	_, err = crmlead.NewImported(id, tid, p, anOrigin(), ids.NewV7().String(), operator, importNow)
	require.ErrorIs(t, err, completeness.ErrAuthor)
	_, err = crmlead.NewImported(id, tid, p, anOrigin(), "", uuid.Nil, importNow)
	require.ErrorIs(t, err, completeness.ErrAuthor)
}

func TestNew_ManualLeadStillNeedsAPhone(t *testing.T) {
	t.Parallel()
	_, err := crmlead.New(crmlead.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String()),
		crmlead.Profile{ContactName: "X"}, ids.NewV7().String(), importNow)
	require.ErrorIs(t, err, crmlead.ErrPhoneInvalid)
}

func TestProfile_NewColumns(t *testing.T) {
	t.Parallel()
	l := imported(t, crmlead.Profile{
		ContactName: "Sharma Medicals", GSTIN: " 27abcde1234f1z5 ", AddressLine1: " Shop 4 ", AddressLine2: " MG Road ",
		DrugLicenceNumbers: " 20B-123, 21B-124 ", ContactPerson: " Ravi Sharma ",
	})
	p := l.Profile()
	require.Equal(t, "27ABCDE1234F1Z5", p.GSTIN)
	require.Equal(t, "Shop 4", p.AddressLine1)
	require.Equal(t, "MG Road", p.AddressLine2)
	require.Equal(t, "20B-123, 21B-124", p.DrugLicenceNumbers)
	require.Equal(t, "Ravi Sharma", p.ContactPerson)
}

func TestProfile_NewColumnsAreChecked(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 201)
	for name, p := range map[string]crmlead.Profile{
		"gstin":                {GSTIN: "27ABCDE1234F1Z"},
		"address_line1":        {AddressLine1: long},
		"address_line2":        {AddressLine2: long},
		"drug_licence_numbers": {DrugLicenceNumbers: long},
		"contact_person":       {ContactPerson: long},
	} {
		p.ContactName = "Sharma Medicals"
		_, err := crmlead.NewImported(crmlead.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String()), p,
			anOrigin(), ids.NewV7().String(), uuid.Nil, importNow)
		require.ErrorIs(t, err, crmlead.ErrInvalid, name)
	}
	_, err := crmlead.NewImported(crmlead.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String()),
		crmlead.Profile{ContactName: "Sharma Medicals", GSTIN: "27ABCDE1234F1Z"}, anOrigin(), ids.NewV7().String(), uuid.Nil, importNow)
	require.ErrorIs(t, err, crmlead.ErrGSTINInvalid)
}

func TestRequirePhone_NamesTheCustomerAndTheField(t *testing.T) {
	t.Parallel()
	l := imported(t, crmlead.Profile{ContactName: "Sharma Medicals"})
	err := l.RequirePhone()
	require.ErrorIs(t, err, completeness.ErrMissingField)
	m, ok := errors.AsType[*completeness.MissingError](err)
	require.True(t, ok)
	require.Equal(t, completeness.MissingError{Kind: completeness.KindCustomer, RecordID: l.ID().String(),
		RecordName: "Sharma Medicals", Field: "phone", Action: completeness.ActionCalling}, *m)

	withPhone := imported(t, crmlead.Profile{ContactName: "Sharma Medicals", PhoneE164: "+919876543210"})
	require.NoError(t, withPhone.RequirePhone())
}

func TestUpdateProfile_AnImportedCustomerWithoutPhoneCanBeEdited(t *testing.T) {
	t.Parallel()
	l := imported(t, crmlead.Profile{ContactName: "Sharma Medicals"})
	by := ids.NewV7().String()
	changed, err := l.UpdateProfile(crmlead.ProfilePatch{City: ptr("Pune"), AddressLine1: ptr("Shop 4"), GSTIN: ptr("27ABCDE1234F1Z5"),
		AddressLine2: ptr("MG Road"), DrugLicenceNumbers: ptr("20B-1"), ContactPerson: ptr("Ravi")}, by, importNow)
	require.NoError(t, err, "the phone is optional for an imported customer")
	require.True(t, changed)
	require.Equal(t, []string{"phone", "pincode", "owner"}, completeness.Fields(l.MissingFields()))
	require.Equal(t, "27", l.Profile().StateCode, "the GSTIN names the state")
	p := l.Profile()
	require.Equal(t, []string{"Shop 4", "MG Road", "27ABCDE1234F1Z5", "20B-1", "Ravi"},
		[]string{p.AddressLine1, p.AddressLine2, p.GSTIN, p.DrugLicenceNumbers, p.ContactPerson})

	changed, err = l.UpdateProfile(crmlead.ProfilePatch{PhoneE164: ptr("+919876543210")}, by, importNow)
	require.NoError(t, err)
	require.True(t, changed)
	require.NotContains(t, completeness.Fields(l.MissingFields()), "phone")

	_, err = l.UpdateProfile(crmlead.ProfilePatch{PhoneE164: ptr("")}, by, importNow)
	require.ErrorIs(t, err, crmlead.ErrPhoneInvalid, "a customer keeps its phone once it has one")
}

func TestUpdateProfile_AManualLeadStillNeedsItsPhone(t *testing.T) {
	t.Parallel()
	l, now := handLead(t)
	_, err := l.UpdateProfile(crmlead.ProfilePatch{PhoneE164: ptr("")}, ids.NewV7().String(), now)
	require.ErrorIs(t, err, crmlead.ErrPhoneInvalid)
}

func TestNewFromPurchaseSnapshot_StreetAndGSTMoveToColumns(t *testing.T) {
	t.Parallel()
	l, err := crmlead.NewFromPurchaseSnapshot(crmlead.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String()), crmlead.PurchaseSnapshot{
		PurchaseID: ids.NewV7().String(), PlatformLeadID: ids.NewV7().String(), ContactName: "Bought", MobileE164: "+919876543210",
		Street: "MG Road 12", HasGst: true, GstNumber: "27ABCDE1234F1Z5",
	}, importNow)
	require.NoError(t, err)
	require.Equal(t, "MG Road 12", l.Profile().AddressLine1)
	require.Equal(t, "27ABCDE1234F1Z5", l.Profile().GSTIN)
}

func TestNewFromPurchaseSnapshot_AGSTNumberThatIsNoGSTINNeverFailsTheIngest(t *testing.T) {
	t.Parallel()
	l, err := crmlead.NewFromPurchaseSnapshot(crmlead.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String()), crmlead.PurchaseSnapshot{
		PurchaseID: ids.NewV7().String(), PlatformLeadID: ids.NewV7().String(), ContactName: "Bought", MobileE164: "+919876543210",
		HasGst: true, GstNumber: "27ABCDE1234F1Y5",
	}, importNow)
	require.NoError(t, err)
	require.Empty(t, l.Profile().GSTIN)
}

func TestSource_Imported(t *testing.T) {
	t.Parallel()
	s, err := crmlead.ParseSource("imported")
	require.NoError(t, err)
	require.Equal(t, crmlead.SourceImported, s)
	require.True(t, crmlead.SourceImported.IsValid())
}

func TestUnmarshalFromDB_KeepsTheImport(t *testing.T) {
	t.Parallel()
	op, imp := uuid.New(), uuid.New()
	l := crmlead.UnmarshalFromDB(crmlead.Snapshot{ID: "x", Origin: &bulkimport.Origin{ImportID: imp, SourceKey: "C1"}, OperatorPersonID: op})
	require.Equal(t, imp.String(), l.ImportID())
	require.Equal(t, op, l.OperatorPersonID())
	require.Equal(t, crmlead.SourceImported, l.Source())
}

// Review t4 I1 (controller ruling, supersedes preflight M13 for the DTO): a lead names every gap that
// blocks an action at ANY stage, because the actions enforce them at any stage (an order's customer
// need not be converted). A prospect without an address shows the gap dispatch refuses on.
func TestMissingFields_AProspectNamesTheGapsItsActionsEnforce(t *testing.T) {
	t.Parallel()
	l, _ := handLead(t)
	require.NotEqual(t, crmlead.StageConverted, l.Stage())
	require.Equal(t, []completeness.Gap{
		{Field: "address", Blocks: []completeness.Action{completeness.ActionDispatch}},
		{Field: "state_code", Blocks: []completeness.Action{completeness.ActionQuoting, completeness.ActionInvoicing}},
	}, l.MissingFields())
}

func TestNewImportedLead_StageCarry(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	origin, err := bulkimport.NewOrigin(uuid.New(), "L-1")
	require.NoError(t, err)
	by := uuid.NewString()
	mk := func(st crmlead.ImportedState) (*crmlead.CrmLead, error) {
		return crmlead.NewImportedLead(crmlead.ID(uuid.NewString()), tenancy.ID(uuid.NewString()),
			crmlead.Profile{ContactName: "Asha Pharma"}, origin, st, by, uuid.Nil, now)
	}
	l, err := mk(crmlead.ImportedState{Stage: crmlead.StageInterested, Temperature: crmlead.TemperatureHot, PendingNote: "call back", PendingFollowUpAt: now.Add(time.Hour)})
	require.NoError(t, err)
	require.Equal(t, crmlead.StageInterested, l.Stage())
	require.Equal(t, crmlead.TemperatureHot, l.Temperature())
	require.True(t, l.ConvertedAt().IsZero())
	require.Equal(t, "call back", l.PendingNote())
	require.Equal(t, now.Add(time.Hour), l.PendingFollowUpAt())

	l, err = mk(crmlead.ImportedState{Stage: crmlead.StageLost, Temperature: crmlead.TemperatureDead, LostReason: "bought elsewhere"})
	require.NoError(t, err)
	require.Equal(t, now, l.LostAt())
	require.Equal(t, by, l.LostByMembershipID())
	require.Equal(t, "bought elsewhere", l.LostReason())

	l, err = mk(crmlead.ImportedState{Stage: crmlead.StageConverted, Temperature: crmlead.TemperatureWarm})
	require.NoError(t, err)
	require.Equal(t, now, l.ConvertedAt())

	for name, st := range map[string]crmlead.ImportedState{
		"lost without a reason":   {Stage: crmlead.StageLost, Temperature: crmlead.TemperatureDead},
		"a reason on a live lead": {Stage: crmlead.StageNew, Temperature: crmlead.TemperatureWarm, LostReason: "x"},
		"unknown stage":           {Stage: "won", Temperature: crmlead.TemperatureWarm},
		"unknown temperature":     {Stage: crmlead.StageNew, Temperature: "lukewarm"},
	} {
		_, err := mk(st)
		require.ErrorIs(t, err, crmlead.ErrInvalid, name)
	}
}
