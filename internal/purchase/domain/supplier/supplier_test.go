package supplier_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

var now = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

func input(d supplier.Details) supplier.NewInput {
	return supplier.NewInput{ID: supplier.ID(ids.NewV7().String()), TenantID: tenant.ID(ids.NewV7().String()),
		Actor: membership.ID(ids.NewV7().String()), Details: d, Now: now}
}

func manufacturer() supplier.Details {
	return supplier.Details{Name: "  Sun Remedies  ", Kind: supplier.KindManufacturer, GSTIN: "29AAACP1234C1Z5",
		PaymentTermsDays: 30, DrugLicence: "KA-W-22B-12345", MfgLicence: "MFG/KA/123"}
}

func TestNew_GSTINFixesStateAndPAN(t *testing.T) {
	t.Parallel()
	s, err := supplier.New(input(manufacturer()))
	require.NoError(t, err)
	d := s.Details()
	require.Equal(t, "Sun Remedies", d.Name)
	require.Equal(t, "29", d.StateCode)
	require.Equal(t, "AAACP1234C", d.PAN)
	require.True(t, s.IsActive())
	require.Len(t, s.PullEvents(), 1)
	require.Empty(t, s.PullEvents(), "events drain once")
}

func TestNew_Refusals(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(*supplier.Details){
		"no name":                    func(d *supplier.Details) { d.Name = " " },
		"unknown kind":               func(d *supplier.Details) { d.Kind = "broker" },
		"bad gstin":                  func(d *supplier.Details) { d.GSTIN = "29AAACP1234C1Z" },
		"pan of another entity":      func(d *supplier.Details) { d.PAN = "AAACQ9999Z" },
		"state against the gstin":    func(d *supplier.Details) { d.StateCode = "09" },
		"terms over a year":          func(d *supplier.Details) { d.PaymentTermsDays = 400 },
		"unknown msme category":      func(d *supplier.Details) { d.MSMECategory = "huge" },
		"no gstin and no state code": func(d *supplier.Details) { d.GSTIN = "" },
	} {
		d := manufacturer()
		mutate(&d)
		_, err := supplier.New(input(d))
		require.ErrorIs(t, err, supplier.ErrInvalid, name)
	}
}

func TestNew_ManufacturerNeedsBothLicences(t *testing.T) {
	t.Parallel()
	d := manufacturer()
	d.MfgLicence = ""
	_, err := supplier.New(input(d))
	require.ErrorIs(t, err, supplier.ErrLicenceRequired)

	d = manufacturer()
	d.Kind, d.DrugLicence, d.MfgLicence = supplier.KindPacking, "", ""
	_, err = supplier.New(input(d))
	require.NoError(t, err, "a packing-material maker needs no drug licence")
}

func TestStateCodeWithoutGSTIN(t *testing.T) {
	t.Parallel()
	d := supplier.Details{Name: "Carton Co", Kind: supplier.KindPacking, StateCode: "27"}
	s, err := supplier.New(input(d))
	require.NoError(t, err)
	require.Equal(t, "27", s.Details().StateCode)
}

func TestDeactivateReactivate(t *testing.T) {
	t.Parallel()
	s, err := supplier.New(input(manufacturer()))
	require.NoError(t, err)
	s.PullEvents()
	require.ErrorIs(t, s.Reactivate(now), supplier.ErrAlreadyActive)
	require.NoError(t, s.Deactivate(now))
	require.False(t, s.IsActive())
	require.ErrorIs(t, s.Deactivate(now), supplier.ErrAlreadyInactive)
	require.NoError(t, s.Reactivate(now))
	require.EqualValues(t, 2, s.Version())
	require.Len(t, s.PullEvents(), 2)
}

func TestUpdateKeepsTheWholeValidated(t *testing.T) {
	t.Parallel()
	s, err := supplier.New(input(manufacturer()))
	require.NoError(t, err)
	d := manufacturer()
	d.Name = ""
	require.ErrorIs(t, s.Update(d, now), supplier.ErrInvalid)
	require.Equal(t, "Sun Remedies", s.Details().Name, "a refused update changes nothing")
	d = manufacturer()
	d.Name = "Sun Remedies Ltd"
	require.NoError(t, s.Update(d, now))
	require.Equal(t, "Sun Remedies Ltd", s.Details().Name)
}

func TestMSMEDueDateCap(t *testing.T) {
	t.Parallel()
	require.True(t, supplier.MSMEMicro.DueDateCapped())
	require.True(t, supplier.MSMESmall.DueDateCapped())
	require.False(t, supplier.MSMEMedium.DueDateCapped())
	require.False(t, supplier.MSMENone.DueDateCapped())
}
