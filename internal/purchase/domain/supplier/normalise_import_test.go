package supplier_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// NormaliseImport is rule 6 of a supplier row: an optional value the supplier cannot keep is dropped
// with a note, so NewImported takes the rest and the row still lands.
func TestNormaliseImport_DropsWhatItCannotKeep(t *testing.T) {
	t.Parallel()
	long := func(n int) string { return strings.Repeat("a", n) }
	for _, tc := range []struct {
		name  string
		in    supplier.Details
		cells supplier.ImportCells
		want  supplier.Details
		note  []completeness.Note
	}{
		{
			name: "an invalid GSTIN: the state comes from the state column",
			in:   supplier.Details{GSTIN: "27abcde", StateCode: "27"},
			want: supplier.Details{StateCode: "27"},
			note: []completeness.Note{{Field: "gstin", Code: "invalid", Original: "27abcde"}},
		},
		{
			name:  "a GSTIN fixes the state and the PAN over a state column it contradicts, noted as the file had it",
			in:    supplier.Details{GSTIN: " 29aaacp1234c1z5 ", StateCode: "27"},
			cells: supplier.ImportCells{State: "Maharashtra"},
			want:  supplier.Details{GSTIN: "29AAACP1234C1Z5", PAN: "AAACP1234C", StateCode: "29"},
			note:  []completeness.Note{{Field: "state", Code: "invalid", Original: "Maharashtra"}},
		},
		{
			name:  "a state column the GSTIN agrees with is kept without a note",
			in:    supplier.Details{GSTIN: "29AAACP1234C1Z5", StateCode: "29"},
			cells: supplier.ImportCells{State: "Karnataka"},
			want:  supplier.Details{GSTIN: "29AAACP1234C1Z5", PAN: "AAACP1234C", StateCode: "29"},
		},
		{
			name: "a PAN the GSTIN contradicts is the GSTIN's",
			in:   supplier.Details{GSTIN: "29AAACP1234C1Z5", PAN: "ABCDE1234F"},
			want: supplier.Details{GSTIN: "29AAACP1234C1Z5", PAN: "AAACP1234C", StateCode: "29"},
			note: []completeness.Note{{Field: "pan", Code: "invalid", Original: "ABCDE1234F"}},
		},
		{
			name: "an invalid PAN",
			in:   supplier.Details{PAN: "12345", StateCode: "27"},
			want: supplier.Details{StateCode: "27"},
			note: []completeness.Note{{Field: "pan", Code: "invalid", Original: "12345"}},
		},
		{
			name: "an unknown state code",
			in:   supplier.Details{StateCode: "55"},
			want: supplier.Details{},
			note: []completeness.Note{{Field: "state", Code: "invalid", Original: "55"}},
		},
		{
			name: "an invalid drug licence is a gap",
			in:   supplier.Details{StateCode: "27", DrugLicence: "DL-1"},
			want: supplier.Details{StateCode: "27"},
			note: []completeness.Note{{Field: "drug_licence", Code: "invalid", Original: "DL-1"}},
		},
		{
			name: "texts over their bounds",
			in: supplier.Details{StateCode: "27", Address: long(501), Phone: long(31), Email: long(201),
				MfgLicence: long(101)},
			want: supplier.Details{StateCode: "27"},
			note: []completeness.Note{
				{Field: "address", Code: "too_long", Original: long(501)},
				{Field: "phone", Code: "too_long", Original: long(31)},
				{Field: "email", Code: "too_long", Original: long(201)},
				{Field: "mfg_licence", Code: "too_long", Original: long(101)},
			},
		},
		{
			name: "a NUL is invalid characters, never quoted",
			in:   supplier.Details{StateCode: "27", Phone: "98\x0001"},
			want: supplier.Details{StateCode: "27"},
			note: []completeness.Note{{Field: "phone", Code: "invalid_characters"}},
		},
		{
			name: "an invalid value holding a NUL is invalid characters, never quoted",
			in:   supplier.Details{GSTIN: "27\x00ABC", StateCode: "27"},
			want: supplier.Details{StateCode: "27"},
			note: []completeness.Note{{Field: "gstin", Code: "invalid_characters"}},
		},
		{
			name:  "payment terms outside 0 to 365 days quote the cell",
			in:    supplier.Details{StateCode: "27", PaymentTermsDays: 400},
			cells: supplier.ImportCells{PaymentTermsDays: " 0400 "},
			want:  supplier.Details{StateCode: "27"},
			note:  []completeness.Note{{Field: "payment_terms_days", Code: "invalid", Original: " 0400 "}},
		},
		{
			name: "payment terms outside 0 to 365 days, without a cell",
			in:   supplier.Details{StateCode: "27", PaymentTermsDays: 400},
			want: supplier.Details{StateCode: "27"},
			note: []completeness.Note{{Field: "payment_terms_days", Code: "invalid", Original: "400"}},
		},
		{
			name: "valid values are kept, trimmed",
			in: supplier.Details{StateCode: " 27 ", Address: " Plot 4, Pune ", Phone: "9876543210", Email: "a@b.in",
				PaymentTermsDays: 30, DrugLicence: " mh-w-20b-54321 ", MfgLicence: " ML/1 "},
			want: supplier.Details{StateCode: "27", Address: "Plot 4, Pune", Phone: "9876543210", Email: "a@b.in",
				PaymentTermsDays: 30, DrugLicence: "MH-W-20B-54321", MfgLicence: "ML/1"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, notes := supplier.NormaliseImport(tc.in, tc.cells)
			require.Equal(t, tc.want, got)
			require.Equal(t, tc.note, notes)
		})
	}
}

// What NormaliseImport keeps, NewImported takes: only the name and the state stay the row's to fix.
func TestNormaliseImport_NewImportedTakesWhatItKeeps(t *testing.T) {
	t.Parallel()
	d, _ := supplier.NormaliseImport(supplier.Details{Name: "Medisun Labs", Kind: supplier.KindManufacturer, GSTIN: "bad",
		StateCode: "27", PAN: "bad", DrugLicence: "x", Phone: strings.Repeat("9", 40), PaymentTermsDays: -1}, supplier.ImportCells{})
	s, err := supplier.NewImported(input(d))
	require.NoError(t, err)
	require.Equal(t, []string{"drug_licence", "mfg_licence"}, completeness.Fields(s.MissingFields()))
}

func TestNewImported_StartsInactiveWhenTheRowSaysSo(t *testing.T) {
	t.Parallel()
	in := manufacturerWithoutLicences()
	in.Inactive = true
	s, err := supplier.NewImported(in)
	require.NoError(t, err)
	require.False(t, s.IsActive())
	require.Empty(t, s.PullEvents())
}

func TestNew_ASupplierMadeByHandStartsActive(t *testing.T) {
	t.Parallel()
	in := input(manufacturer())
	in.Inactive = true
	_, err := supplier.New(in)
	require.ErrorIs(t, err, supplier.ErrInvalid)
}
