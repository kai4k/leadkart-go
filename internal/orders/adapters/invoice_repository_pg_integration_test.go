//go:build integration

// arch-test:no-timeout-needed — per-test clone database; each case is a few short tenant-scoped txs.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// The invoice is the document as issued: every printed party, term and batch is read back from its own row.
//
// SQL-contract: snapshot column round trip and tenant RLS
func TestInvoiceRepository_SnapshotRoundTripsAndIsTenantOwned(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	o := b.newOrder(uuid.NewString(), b.confirmed, b.packed)
	line := o.ConfirmedItems()[0]
	items, err := invoice.AssignBatches(o.ConfirmedItems(), map[string][]quotation.LineBatch{line.ProductID: {{
		BatchID: uuid.NewString(), BatchNumber: "B-1", ExpiryMonth: "2028-01", ManufacturedOn: "2026-02-01",
		MRPPaise: 9900, Quantity: int64(line.Quantity + line.FreeQuantity),
	}}})
	require.NoError(t, err)

	in := invoice.NewInput{
		ID: invoice.ID(uuid.NewString()), TenantID: b.tid, OrderID: o.ID(),
		Buyer: invoice.Buyer{
			LeadID: o.CustomerLeadID().String(), Name: "City Medicos", GSTIN: "29ABCPE1234F1Z5", ContactPerson: "Asha",
			PhoneE164: "+919800000001", Email: "shop@example.com", AddressLine1: "1 Main Road", AddressLine2: "Near Park",
			City: "Bengaluru", District: "Bengaluru Urban", Pincode: "560001", StateCode: "29", PAN: "ABCPE1234F",
			DrugLicenceNumbers: "KA-20B-1",
		},
		Seller: invoice.Seller{
			LegalName: "Seller Pvt Ltd", DisplayName: "Seller", Street: "2 Trade Street", City: "Bengaluru",
			District: "Bengaluru Urban", Pincode: "560002", StateCode: "29", GSTIN: "29ABCDE1234F1Z5", PAN: "ABCDE1234F",
			Phone: "+919800000002", Email: "bills@example.com", Website: "example.com",
			Licences:   []invoice.Licence{{Forms: []string{"20B"}, Number: "KA-20B-2", ValidTo: "2030-01-31"}},
			LogoFileID: uuid.NewString(), SignatureFileID: uuid.NewString(), SignatoryName: "Ravi", SignatoryTitle: "Partner",
		},
		Payment: invoice.Payment{
			Bank:  &invoice.Bank{Name: "Seller Pvt Ltd", Bank: "SBI", Branch: "MG Road", IFSC: "SBIN0000001", AccountNumber: "1234567890"},
			UPIID: "seller@upi", ShowUPIQR: true,
		},
		Terms:     invoice.Terms{InvoiceTerms: "30 days", Declaration: "True and correct", Jurisdiction: "Bengaluru"},
		LineItems: items, TaxBasis: o.TaxBasis(), Totals: o.Totals(), TaxRule: gsttax.Sales{},
		IssuedAt: nowUTC(), Issuer: invoice.Issuer{MembershipID: b.actor},
		TermsDays: 30, DueOn: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	repo := adapters.NewInvoiceRepository(b.pool, b.tx)
	require.NoError(t, b.tx.WithinTx(b.ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if in.Number, err = adapters.NewInvoiceNumberAllocator(b.pool).Allocate(ctx, b.tid, nowUTC(), invoicenumber.KindInvoice); err != nil {
			return err
		}
		inv, err := invoice.New(in)
		if err != nil {
			return err
		}
		return repo.Add(ctx, inv)
	}))

	got, err := repo.GetByID(b.ctx, b.tid, in.ID)
	require.NoError(t, err)
	require.Equal(t, in.Number.String(), got.Number().String())
	require.Equal(t, in.Buyer, got.Buyer())
	require.Equal(t, in.Seller, got.Seller())
	require.Equal(t, in.Payment, got.Payment())
	require.Equal(t, in.Terms, got.Terms())
	require.Equal(t, in.TermsDays, got.TermsDays())
	require.Equal(t, in.DueOn, got.DueOn().UTC())
	require.Equal(t, items[0].Batches, got.LineItems()[0].Batches)
	require.Equal(t, in.Totals, got.Totals())

	_, err = repo.GetByID(b.ctx, b.tid, invoice.ID(uuid.NewString()))
	require.ErrorIs(t, err, invoice.ErrNotFound)
	_, err = repo.GetByID(b.ctx, tenancy.ID(uuid.NewString()), in.ID)
	require.ErrorIs(t, err, invoice.ErrNotFound)
}
