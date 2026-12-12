package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
)

type itc04Reader struct {
	query.JobWorkReader
	out   query.Itc04
	reads int
}

func (r *itc04Reader) Itc04(context.Context, tenant.ID, time.Time, time.Time, int) (query.Itc04, error) {
	r.reads++
	return r.out, nil
}

type companyFacts struct{ gst company.GST }

func (c companyFacts) CompanyGST(context.Context, tenant.ID) (company.GST, error) { return c.gst, nil }

func itc04Query() query.Itc04Query {
	return query.Itc04Query{TenantID: tenant.ID("t-1"), From: queriesNow.AddDate(0, -1, 0), To: queriesNow}
}

// A company without a GSTIN has no state: the return is refused as the missing_field problem of
// purchasing (preflight M5) before any row is read.
func TestItc04_CompanyWithoutGSTINIsRefused(t *testing.T) {
	t.Parallel()
	r := &itc04Reader{}
	h := query.NewItc04Handler(r, companyFacts{gst: company.GST{ID: "t-1", Name: "Medisun"}})

	_, err := h.Handle(t.Context(), itc04Query())

	var miss *completeness.MissingError
	require.ErrorIs(t, err, company.ErrMissingGSTIN)
	require.ErrorAs(t, err, &miss)
	require.Equal(t, "gstin", miss.Field)
	require.Equal(t, "Medisun", miss.RecordName)
	require.Zero(t, r.reads)
}

// A job worker in the company's state is taxed CGST + SGST; in another state IGST.
func TestItc04_RatesFollowTheCompanysState(t *testing.T) {
	t.Parallel()
	r := &itc04Reader{out: query.Itc04{Sent: []query.Itc04Sent{
		{StateCode: "27", GSTRateBps: 1800}, {StateCode: "29", GSTRateBps: 1800},
	}}}
	h := query.NewItc04Handler(r, companyFacts{gst: company.GST{ID: "t-1", Name: "Medisun", StateCode: "27"}})

	got, err := h.Handle(t.Context(), itc04Query())

	require.NoError(t, err)
	require.NotZero(t, got.Sent[0].Rates.CGSTBps)
	require.Zero(t, got.Sent[0].Rates.IGSTBps)
	require.NotZero(t, got.Sent[1].Rates.IGSTBps)
}
