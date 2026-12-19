package completeness_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
)

func TestGapOf_TheGapTable(t *testing.T) {
	t.Parallel()
	require.Equal(t, []completeness.Action{"quoting", "invoicing"}, completeness.GapOf("product", "hsn_code").Blocks)
	require.Empty(t, completeness.GapOf("product", "dosage_form").Blocks)
	require.Equal(t, []completeness.Action{"calling"}, completeness.GapOf("customer", "phone").Blocks)
}

func TestGapOf_EveryRowOfTheTable(t *testing.T) {
	t.Parallel()
	quoteInvoice := []completeness.Action{completeness.ActionQuoting, completeness.ActionInvoicing}
	none := []completeness.Action{} // blocks nothing: an empty list, never nil
	cases := []struct {
		kind   completeness.Kind
		field  string
		blocks []completeness.Action
	}{
		{completeness.KindProduct, "hsn_code", quoteInvoice},
		{completeness.KindProduct, "gst_rate", []completeness.Action{completeness.ActionQuoting, completeness.ActionInvoicing, completeness.ActionPurchasing}},
		{completeness.KindProduct, "dosage_form", none},
		{completeness.KindProduct, "pack_size", none},
		{completeness.KindProduct, "drug_schedule", none},
		{completeness.KindBatch, "expiry_date", []completeness.Action{completeness.ActionSelling}},
		{completeness.KindBatch, "mrp", quoteInvoice},
		{completeness.KindBatch, "purchase_price", none},
		{completeness.KindBatch, "manufacturer_name", none},
		{completeness.KindBatch, "manufacturing_licence_number", none},
		{completeness.KindSupplier, "drug_licence", []completeness.Action{completeness.ActionReceivingGoods}},
		{completeness.KindSupplier, "mfg_licence", []completeness.Action{completeness.ActionReceivingGoods}},
		{completeness.KindCustomer, "phone", []completeness.Action{completeness.ActionCalling}},
		{completeness.KindCustomer, "pincode", []completeness.Action{completeness.ActionDispatch}},
		{completeness.KindCustomer, "address", []completeness.Action{completeness.ActionDispatch}},
		{completeness.KindCustomer, "state_code", quoteInvoice},
		{completeness.KindCompany, "gstin", []completeness.Action{completeness.ActionQuoting, completeness.ActionInvoicing, completeness.ActionPurchasing}},
		{completeness.KindCompany, "state", []completeness.Action{completeness.ActionInvoicing}},
		{completeness.KindCompany, "pan", none},
		{completeness.KindCompany, "drug_licence", []completeness.Action{completeness.ActionInvoicing}},
		{completeness.KindCompany, "phone", none},
		{completeness.KindCompany, "address", none},
		{completeness.KindProduct, "colour", none},
		{completeness.KindBatch, "hsn_code", none}, // a field of another kind blocks nothing here
	}
	for _, c := range cases {
		t.Run(string(c.kind)+"."+c.field, func(t *testing.T) {
			t.Parallel()
			g := completeness.GapOf(c.kind, c.field)
			require.Equal(t, c.field, g.Field)
			require.Equal(t, c.blocks, g.Blocks)
		})
	}
}

func TestGapOf_ReturnsACopyTheCallerMayChange(t *testing.T) {
	t.Parallel()
	g := completeness.GapOf(completeness.KindProduct, "hsn_code")
	g.Blocks[0] = "nothing"
	require.Equal(t, completeness.ActionQuoting, completeness.GapOf(completeness.KindProduct, "hsn_code").Blocks[0])
}

func TestFields_KeepsTheOrder(t *testing.T) {
	t.Parallel()
	gaps := []completeness.Gap{
		completeness.GapOf(completeness.KindProduct, "pack_size"),
		completeness.GapOf(completeness.KindProduct, "hsn_code"),
	}
	require.Equal(t, []string{"pack_size", "hsn_code"}, completeness.Fields(gaps))
	require.Equal(t, []string{}, completeness.Fields(nil))
}

func TestMissingError_MatchesErrMissingField(t *testing.T) {
	t.Parallel()
	var err error = &completeness.MissingError{
		Kind: completeness.KindBatch, RecordID: "b1", RecordName: "NB24", Field: "expiry_date", Action: completeness.ActionSelling,
	}
	wrapped := fmt.Errorf("reserve: %w", err)
	require.ErrorIs(t, wrapped, completeness.ErrMissingField)
	var m *completeness.MissingError
	require.ErrorAs(t, wrapped, &m)
	require.Equal(t, "NB24", m.RecordName)
	require.Contains(t, err.Error(), "NB24")
	require.Contains(t, err.Error(), "expiry_date")
	require.Contains(t, err.Error(), "selling")
	require.NotErrorIs(t, errors.New("other"), completeness.ErrMissingField)
}

func TestGapsOf_NamesWhatEachFieldBlocksAndNeverNil(t *testing.T) {
	t.Parallel()
	gaps := completeness.GapsOf(completeness.KindProduct, []string{"pack_size", "gst_rate"})
	require.Equal(t, []completeness.Gap{
		{Field: "pack_size", Blocks: []completeness.Action{}},
		{Field: "gst_rate", Blocks: []completeness.Action{completeness.ActionQuoting, completeness.ActionInvoicing, completeness.ActionPurchasing}},
	}, gaps)
	require.Equal(t, []completeness.Gap{}, completeness.GapsOf(completeness.KindBatch, nil))
}

// The import landing answers (crm, identity, inventory, purchase) build their gaps with GapOf one by one:
// a field that blocks nothing must still answer "blocks": [] (the contract's required array), never null.
func TestGapOf_AFieldThatBlocksNothingAnswersAnEmptyListNeverNull(t *testing.T) {
	t.Parallel()
	g := completeness.GapOf(completeness.KindProduct, "dosage_form")
	require.NotNil(t, g.Blocks)
	b, err := json.Marshal(g)
	require.NoError(t, err)
	require.JSONEq(t, `{"field":"dosage_form","blocks":[]}`, string(b))
}

func TestGap_WireShape(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal(completeness.GapsOf(completeness.KindBatch, []string{"expiry_date", "purchase_price"}))
	require.NoError(t, err)
	require.JSONEq(t, `[{"field":"expiry_date","blocks":["selling"]},{"field":"purchase_price","blocks":[]}]`, string(b))
}

func TestNote_WireShape(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal(completeness.Note{Field: "hsn_code", Code: "invalid", Original: "12"})
	require.NoError(t, err)
	require.JSONEq(t, `{"field":"hsn_code","code":"invalid","original":"12"}`, string(b))

	// a dropped empty value has no original (the API's "original?")
	b, err = json.Marshal(completeness.Note{Field: "pack_size", Code: "invalid"})
	require.NoError(t, err)
	require.JSONEq(t, `{"field":"pack_size","code":"invalid"}`, string(b))
}

// A dropped value is noted with its code and as the file had it, except one holding U+0000: that is
// invalid_characters and never quoted (no Postgres text holds it; the wire contract says original is
// absent), whatever else was wrong with it.
func TestDroppedNote(t *testing.T) {
	t.Parallel()
	require.Equal(t, completeness.Note{Field: "phone", Code: completeness.NoteInvalid, Original: "12x"},
		completeness.DroppedNote("phone", completeness.NoteInvalid, "12x"))
	require.Equal(t, completeness.Note{Field: "phone", Code: completeness.NoteInvalidCharacters},
		completeness.DroppedNote("phone", completeness.NoteInvalid, "98290\x0012345"))
	require.Equal(t, completeness.Note{Field: "city", Code: completeness.NoteInvalidCharacters},
		completeness.DroppedNote("city", completeness.NoteTooLong, "a\x00b"))
}
