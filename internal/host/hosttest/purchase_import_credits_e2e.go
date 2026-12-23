//go:build integration

package hosttest

import (
	"context"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
	"github.com/leadkart/leadkart-go/internal/purchase/purchasetest"
)

func PurchaseImportPreviewPath(importID string) string {
	return "/api/v1/purchase/imports/" + importID + "/credit-application-proposals"
}

func purchaseImportApplyPath(importID string) string {
	return "/api/v1/purchase/imports/" + importID + "/credit-applications"
}

// importedSupplier posts, as one import, the supplier's opening difference credit of 10.00 and bills of 6.00 (older) and
// 8.00; it returns the import id and the opening ids by number.
func (r PurchaseRig) ImportedSupplier(t *testing.T) (importID string, ids map[string]string) {
	t.Helper()
	importID = uuid.NewString()
	ids = map[string]string{}
	tid := tenancy.ID(r.Reg.TenantID)
	add := func(kind openingpayable.Kind, open int64, number string, monthsAgo, terms int) {
		o, err := openingpayable.New(openingpayable.NewInput{ID: openingpayable.ID(uuid.NewString()), TenantID: tid, SupplierID: r.SupplierID,
			Kind: kind, Number: number, BillDate: PurchaseDay().AddDate(0, -monthsAgo, 0), TermsDays: terms, OpenPaise: open, ImportID: importID,
			Actor: memberid.ID(r.Reg.MembershipID), Now: time.Now().UTC()})
		if err != nil {
			t.Fatal(err)
		}
		if err := purchaseadapters.NewOpeningPayableRepository(r.F.Pool, pg.NewTransactor(r.F.Pool)).
			AddMany(t.Context(), tid, []*openingpayable.OpeningPayable{o}); err != nil {
			t.Fatalf("post the opening %s: %v", number, err)
		}
		ids[number] = o.ID().String()
	}
	add(openingpayable.KindBill, 600, "OLD-1", 3, 30)
	add(openingpayable.KindBill, 800, "NEW-2", 2, 30)
	add(openingpayable.KindOnAccount, -1000, "ADV-1", 1, 0)
	return importID, ids
}

func (r PurchaseRig) ImportPreview(t *testing.T, importID string) purchaseports.ImportCreditPreviewDto {
	t.Helper()
	x := r.F.AuthedJSON(t, http.MethodGet, PurchaseImportPreviewPath(importID), r.Tok, nil)
	r.F.WantStatus(t, "preview", x, http.StatusOK)
	return DecodeInto[purchaseports.ImportCreditPreviewDto](t, x.Body)
}

func (r PurchaseRig) ImportConfirm(t *testing.T, tok, importID, commandID, fingerprint string) HttpResp {
	t.Helper()
	return r.F.DoWithHeaders(t, http.MethodPost, purchaseImportApplyPath(importID), tok, purchaseports.ApplyImportCreditsRequest{Fingerprint: fingerprint},
		map[string]string{"X-Command-Id": commandID})
}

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

func (r PurchaseRig) ApplicationRows(t *testing.T) int { t.Helper(); return len(r.authors(t)) }

// authoredBy counts the applications by the member (operator "") or by the operator with no member.
func (r PurchaseRig) AuthoredBy(t *testing.T, member, operator string) (n int) {
	t.Helper()
	for _, a := range r.authors(t) {
		if member != "" && a.CreatedBy == member || member == "" && a.CreatedBy == "" && a.OperatorPerson == operator {
			n++
		}
	}
	return n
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
