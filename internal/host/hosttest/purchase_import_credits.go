//go:build integration

package hosttest

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/purchasetest"
)

func (r PurchaseRig) OpeningOwes(t *testing.T, id string) int64 {
	t.Helper()
	return int64(Num(r.Get(t, "/opening-payables/"+id), "outstanding_paise"))
}

// authors lists who wrote each of the company's credit applications.
func (r PurchaseRig) authors(t *testing.T) []purchasetest.ApplicationAuthors {
	t.Helper()
	return r.AuthorsOf(t, r.SupplierID)
}

// authorsOf is authors for one supplier.
func (r PurchaseRig) AuthorsOf(t *testing.T, supplierID string) []purchasetest.ApplicationAuthors {
	t.Helper()
	var out []purchasetest.ApplicationAuthors
	if err := pg.NewTransactor(r.F.Pool).WithinTxPgxTenant(t.Context(), tenancy.ID(r.Reg.TenantID), func(ctx context.Context, tx pgx.Tx) (err error) {
		out, err = purchasetest.CreditApplicationAuthors(ctx, tx, tenancy.ID(r.Reg.TenantID), supplierID)
		return err
	}); err != nil {
		t.Fatalf("list the applications: %v", err)
	}
	return out
}

// seedBigImport posts one import of n suppliers: per supplier an on-account payment of 10.00 and two bills of 6.00. The
// suppliers are real; the openings are written as the schema owner (the confirm, not the import, is under test).
func (r PurchaseRig) SeedBigImport(t *testing.T, importID string, n int) (supplierIDs []string) {
	t.Helper()
	tid := tenancy.ID(r.Reg.TenantID)
	repo := purchaseadapters.NewSupplierRepository(r.F.Pool, pg.NewTransactor(r.F.Pool))
	sup := make([]string, n)
	for i := range sup {
		s, err := supplier.New(supplier.NewInput{ID: supplier.ID(uuid.NewString()), TenantID: tid, Actor: memberid.ID(r.Reg.MembershipID),
			Details: supplier.Details{Name: "Carton Co " + strconv.Itoa(i), Kind: supplier.KindPacking, StateCode: "29", PaymentTermsDays: 30}, Now: time.Now().UTC()})
		if err != nil {
			t.Fatal(err)
		}
		if err := repo.Add(t.Context(), s); err != nil {
			t.Fatalf("add supplier %d: %v", i, err)
		}
		sup[i] = s.ID().String()
	}
	// per supplier: an on-account credit of 10.00 and two bills of 6.00, as the schema owner's old
	// generate_series wrote them (the confirm, not the import, is under test)
	today := time.Now().UTC()
	rows := make([]purchasetest.OpeningRow, 0, n*3)
	for g := 0; g < n*3; g++ {
		m := g % 3
		row := purchasetest.OpeningRow{ID: purchasetest.NewOpeningID(), SupplierID: sup[g/3], Kind: "bill", Number: "B-" + strconv.Itoa(g),
			BillDate: today.AddDate(0, 0, -200+m), TermsDays: 30, OpenPaise: 600}
		row.DueOn = row.BillDate.AddDate(0, 0, 30)
		if m == 0 {
			row.Kind, row.Number, row.TermsDays, row.OpenPaise, row.DueOn = "on_account", "OA-"+strconv.Itoa(g), 0, -1000, row.BillDate
		}
		rows = append(rows, row)
	}
	if err := pg.NewTransactor(r.F.Pool).WithinTxPgxTenant(t.Context(), tenancy.ID(r.Reg.TenantID), func(ctx context.Context, tx pgx.Tx) error {
		return purchasetest.InsertOpeningPayables(ctx, tx, tenancy.ID(r.Reg.TenantID), importID, r.Reg.MembershipID, rows)
	}); err != nil {
		t.Fatalf("seed the openings: %v", err)
	}
	return sup
}
