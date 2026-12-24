//go:build integration

package adapters_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/companysettings/adapters"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/documentsettings"
)

// SQL-contract: the document_settings upsert, its version guard and its tenant scoping.
func TestDocumentSettingsRepository_RoundTripsAndKeepsTenantsApart(t *testing.T) {
	t.Parallel()
	p := pool(t)
	repo := adapters.NewDocumentSettingsRepository(p, pg.NewTransactor(p))
	tid, other := seedTenant(t, p), seedTenant(t, p)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	fields := documentsettings.Defaults()
	fields.LogoFileID, fields.SignatureFileID = ids.NewV7().String(), ids.NewV7().String()
	account, err := bankaccount.NewAccount(bankaccount.ID(ids.NewV7().String()), tid,
		bankaccount.Fields{Name: "HDFC current", Bank: "HDFC Bank", IFSC: "HDFC0000123", AccountNumber: "50100012345678"},
		memberid.ID(ids.NewV7().String()), fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := adapters.NewBankAccountRepository(p, pg.NewTransactor(p)).Add(ctx, account); err != nil {
		t.Fatal(err)
	}
	fields.PrintBankAccountID = account.ID().String()
	fields.Phone, fields.Email, fields.Website = "+919876500002", "a@acme.test", "https://acme.test"
	fields.SignatoryName, fields.UPIID, fields.ShowUPIQR = "Asha Rao", "acme@hdfc", true
	fields.InvoiceTerms, fields.Declaration, fields.Jurisdiction = "line one\nline two", "true and correct", "Panchkula"
	fields.CopyLabels["invoice"] = []string{"Original"}
	want, err := fields.Clean()
	if err != nil {
		t.Fatal(err)
	}
	by := documentsettings.Author{MembershipID: memberid.ID(ids.NewV7().String()), OperatorID: ids.NewV7().String()}

	save := func(expected int64) error {
		return repo.UpdateByID(ctx, tid, func(s *documentsettings.Settings) (bool, error) {
			return true, s.Replace(fields, expected, by, fixedNow)
		})
	}
	// A mutator that declines writes nothing: the version-0 row still reads as never saved.
	if err := repo.UpdateByID(ctx, tid, func(*documentsettings.Settings) (bool, error) { return false, nil }); err != nil {
		t.Fatal(err)
	}
	if got, err := repo.GetByID(ctx, tid); err != nil || got.Version() != 0 {
		t.Fatalf("after a declined save: %v %v", got, err)
	}
	if err := save(0); err != nil {
		t.Fatal(err)
	}
	if err := save(0); !errors.Is(err, documentsettings.ErrVersionConflict) {
		t.Fatalf("stale save: %v", err)
	}

	got, err := repo.GetByID(ctx, tid)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version() != 1 || cmp.Diff(want, got.Fields()) != "" || got.UpdatedBy() != by || !got.UpdatedAt().Equal(fixedNow) {
		t.Fatalf("stored = v%d %+v by %+v at %v", got.Version(), got.Fields(), got.UpdatedBy(), got.UpdatedAt())
	}
	if theirs, err := repo.GetByID(ctx, other); err != nil || theirs.Version() != 0 || theirs.Fields().Phone != "" {
		t.Fatalf("another company reads them: %v %v", theirs, err)
	}
}
