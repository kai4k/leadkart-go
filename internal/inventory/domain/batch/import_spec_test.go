package batch_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

func TestImportSpec_LicenceNeverLandsBesideAnotherMakersName(t *testing.T) {
	t.Parallel()
	supplier := batch.MakerFacts{Link: batch.MakerLanded, SupplierID: "00000000-0000-0000-0000-000000000001", Name: "Acme Labs", MfgLicence: "ML-77"}
	for _, tc := range []struct {
		name                 string
		printedName, licence string
		wantName, wantLic    string
	}{
		{"nothing printed takes both", "", "", "Acme Labs", "ML-77"},
		{"the same maker, any case, takes the licence", "acme labs", "", "acme labs", "ML-77"},
		{"another maker keeps its name and takes no licence", "Other Pharma", "", "Other Pharma", ""},
		{"a printed licence is kept", "", "ML-1", "Acme Labs", "ML-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, notes := batch.ImportSpec{BatchNumber: "B", ManufacturerName: tc.printedName, ManufacturingLicenceNumber: tc.licence}.Normalise(supplier)
			require.Empty(t, notes)
			require.Equal(t, tc.wantName, got.Printed.ManufacturerName)
			require.Equal(t, tc.wantLic, got.Printed.ManufacturingLicenceNumber)
			require.Equal(t, supplier.SupplierID, got.Printed.SupplierID)
		})
	}
}

func TestImportSpec_AnAssumedMakerFillsTheMakerFieldsOnCommit(t *testing.T) {
	t.Parallel()
	got, _ := batch.ImportSpec{BatchNumber: "B"}.Normalise(batch.MakerFacts{Link: batch.MakerAssumed})
	require.Equal(t, []string{batch.FieldManufacturerName, batch.FieldManufacturingLicenceNumber}, got.MakerFills)
	named, _ := batch.ImportSpec{BatchNumber: "B", ManufacturerName: "X"}.Normalise(batch.MakerFacts{Link: batch.MakerAssumed})
	require.Empty(t, named.MakerFills)
}
