package company_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
)

// The company's GST state is the first two digits of its GSTIN; a company without one answers the
// missing_field problem of purchasing, naming the company and the field (preflight M5).
func TestGST_State(t *testing.T) {
	t.Parallel()
	got, err := company.GST{ID: "t-1", Name: "Medisun", StateCode: "27"}.State()
	if err != nil || got != "27" {
		t.Fatalf("State() = %q, %v; want 27", got, err)
	}
	_, err = company.GST{ID: "t-1", Name: "Medisun"}.State()
	require.ErrorIs(t, err, company.ErrMissingGSTIN)
	var miss *completeness.MissingError
	if !errors.As(err, &miss) {
		t.Fatalf("a company without a GSTIN answers a MissingError, got %v", err)
	}
	if miss.Field != "gstin" || miss.RecordID != "t-1" || miss.RecordName != "Medisun" || miss.Action != completeness.ActionPurchasing || miss.Kind != completeness.KindCompany {
		t.Fatalf("missing = %+v", miss)
	}
}

// ErrMissingGSTIN is Purchase's own sentinel: a company without a GSTIN matches it and the kernel's
// ErrMissingField, but another record's missing field does not match it.
func TestErrMissingGSTIN_IsNotEveryMissingField(t *testing.T) {
	t.Parallel()
	_, err := company.GST{ID: "t-1", Name: "Medisun"}.State()
	require.ErrorIs(t, err, company.ErrMissingGSTIN)
	require.ErrorIs(t, err, completeness.ErrMissingField)
	other := &completeness.MissingError{Kind: completeness.KindCompany, RecordID: "t-1", Field: "pan", Action: completeness.ActionPurchasing}
	require.NotErrorIs(t, other, company.ErrMissingGSTIN)
}
