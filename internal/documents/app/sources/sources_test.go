package sources_test

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/app/sources"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

var day = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// records is a fake of every reader the sources take.
type records struct {
	settings query.PrintFacts
	asOf     *[]time.Time
	order    query.PurchaseOrderFacts
	note     query.DebitNoteFacts
	challan  query.JobWorkChallanFacts
	slip     query.DepositSlipFacts
	err      error
}

func (records) CompanyProfile(context.Context, tenant.ID) (query.CompanyFacts, error) {
	return query.CompanyFacts{
		LegalName: "Acme Pharma Private Limited", DisplayName: "Acme", Street: "12 Industrial Area",
		City: "Baddi", District: "Solan", Pincode: "173205", StateCode: "02", GSTIN: "02AAACA1234A1Z5", PAN: "AAACA1234A",
	}, nil
}

func (r records) ValidLicences(_ context.Context, _ tenant.ID, on time.Time) ([]query.LicenceFacts, error) {
	if r.asOf != nil {
		*r.asOf = append(*r.asOf, on)
	}
	return []query.LicenceFacts{{Forms: []string{"20B"}, Number: "HP-1", ValidTo: "2029-03-31"}}, nil
}

func (r records) PrintSettings(context.Context, tenant.ID) (query.PrintFacts, error) {
	return r.settings, nil
}

func (r records) PurchaseOrder(context.Context, tenant.ID, string) (query.PurchaseOrderFacts, error) {
	return r.order, r.err
}

func (r records) DebitNote(context.Context, tenant.ID, string) (query.DebitNoteFacts, error) {
	return r.note, r.err
}

func (r records) JobWorkChallan(context.Context, tenant.ID, string) (query.JobWorkChallanFacts, error) {
	return r.challan, r.err
}

func (r records) DepositSlip(context.Context, tenant.ID, string) (query.DepositSlipFacts, error) {
	return r.slip, r.err
}

// stored is a fake file store: a file's bytes are its id.
type stored struct{}

func (stored) Handle(_ context.Context, q query.GetFileQuery) (query.FileContent, error) {
	return query.FileContent{Body: io.NopCloser(bytes.NewBufferString(string(q.ID)))}, nil
}

func TestLetterhead_MergesProfileLicencesAndSettings(t *testing.T) {
	t.Parallel()
	var asOf []time.Time
	r := records{asOf: &asOf, settings: query.PrintFacts{LogoFileID: "logo-file", Phone: "9800000000", SignatoryTitle: "Partner"}}

	head, err := sources.NewLetterheads(r, stored{}).Letterhead(t.Context(), "t1", day)

	require.NoError(t, err)
	assert.Equal(t, []string{"12 Industrial Area", "Baddi, Solan 173205"}, head.AddressLines)
	assert.Equal(t, "Himachal Pradesh", head.StateName)
	assert.Equal(t, "9800000000", head.Phone)
	assert.Equal(t, "Partner", head.SignatoryTitle)
	assert.Equal(t, []printdoc.Licence{{Forms: []string{"20B"}, Number: "HP-1", ValidTo: "2029-03-31"}}, head.Licences)
	assert.Equal(t, []time.Time{day}, asOf, "licences are those valid on the day")
	require.NotNil(t, head.Logo)
	assert.Equal(t, []byte("logo-file"), head.Logo.PNG)
	assert.Nil(t, head.Signature, "none set")
}

func loaders(r records) printdoc.Loaders {
	heads := sources.NewLetterheads(r, stored{})
	return printdoc.Loaders{
		kind.PurchaseOrder:  sources.PurchaseOrder{Orders: r, Letterheads: heads},
		kind.DebitNote:      sources.DebitNote{Notes: r, Letterheads: heads},
		kind.JobWorkChallan: sources.JobWorkChallan{Challans: r, Letterheads: heads},
		kind.DepositSlip:    sources.DepositSlip{Slips: r, Letterheads: heads},
	}
}

func TestSources_AMissingRecordIsNotFound(t *testing.T) {
	t.Parallel()
	for slug, loader := range loaders(records{err: query.ErrFactsNotFound}) {
		t.Run(string(slug), func(t *testing.T) {
			t.Parallel()
			_, err := loader.Load(t.Context(), printdoc.LoadQuery{TenantID: "t1", SourceID: "x"})
			assert.ErrorIs(t, err, printdoc.ErrSourceNotFound)
		})
	}
}

func TestPurchaseOrderSource_DraftIsNotReady(t *testing.T) {
	t.Parallel()
	_, err := loaders(records{order: query.PurchaseOrderFacts{Draft: true}})[kind.PurchaseOrder].
		Load(t.Context(), printdoc.LoadQuery{TenantID: "t1", SourceID: "x"})
	assert.ErrorIs(t, err, printdoc.ErrSourceNotReady)
}

func TestPurchaseOrderSource_TotalsItsLinesAtItsVersion(t *testing.T) {
	t.Parallel()
	order := query.PurchaseOrderFacts{
		Number: "PO-0001", Date: day, Version: 3, Cancelled: true,
		Supplier: query.SupplierFacts{Name: "Maker", StateCode: "29", DrugLicence: "KA-1", MfgLicence: "M-2"},
		Lines: []query.PurchaseOrderLineFacts{
			{TaxablePaise: 1000, TaxPaise: 120, AmountPaise: 1120}, {TaxablePaise: 500, TaxPaise: 60, AmountPaise: 560},
		},
	}
	doc, err := loaders(records{order: order})[kind.PurchaseOrder].Load(t.Context(), printdoc.LoadQuery{TenantID: "t1", SourceID: "x"})

	require.NoError(t, err)
	assert.Equal(t, int64(3), doc.Meta().SourceVersion)
	assert.Empty(t, doc.Meta().CopyLabels)
	data, ok := doc.Data().(*sources.PurchaseOrderData)
	require.True(t, ok)
	assert.True(t, data.Cancelled)
	assert.Equal(t, int64(1680), data.TotalPaise)
	assert.Equal(t, "DL KA-1, MfgL M-2", data.Supplier.DrugLicences)
	assert.Equal(t, "Karnataka", data.Supplier.StateName)
}

func TestDebitNoteSource_PendingIsNotReady(t *testing.T) {
	t.Parallel()
	_, err := loaders(records{note: query.DebitNoteFacts{}})[kind.DebitNote].
		Load(t.Context(), printdoc.LoadQuery{TenantID: "t1", SourceID: "x"})
	assert.ErrorIs(t, err, printdoc.ErrSourceNotReady)
}

func TestJobWorkChallanSource_PlaceOfSupplyIsTheJobWorkersState(t *testing.T) {
	t.Parallel()
	challan := query.JobWorkChallanFacts{Date: day, ReturnDueOn: day.AddDate(1, 0, 0), JobWorker: query.SupplierFacts{StateCode: "29"}}

	doc, err := loaders(records{challan: challan})[kind.JobWorkChallan].Load(t.Context(), printdoc.LoadQuery{TenantID: "t1", SourceID: "x"})

	require.NoError(t, err)
	data, ok := doc.Data().(*sources.JobWorkChallanData)
	require.True(t, ok)
	assert.Equal(t, "Karnataka 29", data.PlaceOfSupply)
	assert.Equal(t, "2027-12-01", data.ReturnDueOn)
}

func TestDepositSlipSource_EveryChangeIsAnotherFile(t *testing.T) {
	t.Parallel()
	keyOf := func(amount int64) string {
		slip := query.DepositSlipFacts{
			Number: "DS-0001", Date: day, TotalPaise: amount,
			Cheques: []query.SlipChequeFacts{{Number: "000123", AmountPaise: amount}},
		}
		doc, err := loaders(records{slip: slip})[kind.DepositSlip].Load(t.Context(), printdoc.LoadQuery{TenantID: "tenant", SourceID: "slip"})
		require.NoError(t, err)
		return doc.Meta().ParamsKey
	}
	first := keyOf(100)
	assert.Equal(t, first, keyOf(100), "an unchanged slip is the same file")
	assert.NotEqual(t, first, keyOf(200), "other lines, another file")
	assert.LessOrEqual(t, len(first), 64, "the archive's limit")
}
