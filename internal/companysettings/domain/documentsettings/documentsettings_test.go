package documentsettings_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/documentsettings"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

const company = tenant.ID("01890000-0000-7000-8000-000000000001")

var (
	at = time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	by = documentsettings.Author{MembershipID: membership.ID("01890000-0000-7000-8000-000000000002")}
)

func TestDocumentSettings_DefaultsWhenNeverSaved(t *testing.T) {
	t.Parallel()
	s, err := documentsettings.New(company)
	if err != nil {
		t.Fatal(err)
	}
	f := s.Fields()
	if s.Version() != 0 || f.SignatoryTitle != "Authorised signatory" || f.ShowUPIQR {
		t.Fatalf("defaults = version %d, %+v", s.Version(), f)
	}
	if f.Declaration != documentsettings.DefaultDeclaration {
		t.Fatalf("declaration = %q", f.Declaration)
	}
	want := map[string][]string{
		"invoice":          {"Original for recipient", "Duplicate for transporter", "Triplicate for supplier"},
		"credit-note":      {"Original for recipient", "Duplicate for supplier"},
		"debit-note":       {"Original for recipient", "Duplicate for supplier"},
		"job-work-challan": {"Original for consignee", "Duplicate for transporter", "Triplicate for consigner"},
		"packing-slip":     {"Original", "Duplicate"},
	}
	if len(f.CopyLabels) != len(want) {
		t.Fatalf("copy labels = %v", f.CopyLabels)
	}
	for k, labels := range want {
		if !slices.Equal(f.CopyLabels[k], labels) {
			t.Errorf("%s = %v, want %v", k, f.CopyLabels[k], labels)
		}
	}
}

func TestDocumentSettings_FieldRefusals(t *testing.T) {
	t.Parallel()
	long := func(n int) string { return strings.Repeat("a", n) }
	labels := func(k string, l ...string) func(*documentsettings.Fields) {
		return func(f *documentsettings.Fields) { f.CopyLabels = map[string][]string{k: l} }
	}
	cases := []struct {
		name        string
		set         func(*documentsettings.Fields)
		field, code string
	}{
		{"phone not a mobile", func(f *documentsettings.Fields) { f.Phone = "12345" }, "phone", "invalid"},
		{"phone too long", func(f *documentsettings.Fields) { f.Phone = long(21) }, "phone", "too_long"},
		{"email two ats", func(f *documentsettings.Fields) { f.Email = "a@b@c.in" }, "email", "invalid"},
		{"email no domain", func(f *documentsettings.Fields) { f.Email = "a@" }, "email", "invalid"},
		{"email too long", func(f *documentsettings.Fields) { f.Email = long(250) + "@a.in" }, "email", "too_long"},
		{"website no scheme", func(f *documentsettings.Fields) { f.Website = "leadkart.in" }, "website", "invalid"},
		{"website script", func(f *documentsettings.Fields) { f.Website = "javascript:alert(1)" }, "website", "invalid"},
		{"website too long", func(f *documentsettings.Fields) { f.Website = "https://" + long(200) }, "website", "too_long"},
		{"signatory name", func(f *documentsettings.Fields) { f.SignatoryName = long(101) }, "signatory_name", "too_long"},
		{"signatory title", func(f *documentsettings.Fields) { f.SignatoryTitle = long(61) }, "signatory_title", "too_long"},
		{"terms", func(f *documentsettings.Fields) { f.InvoiceTerms = long(2001) }, "invoice_terms", "too_long"},
		{"terms control", func(f *documentsettings.Fields) { f.InvoiceTerms = "a\x07b" }, "invoice_terms", "invalid_characters"},
		{"declaration", func(f *documentsettings.Fields) { f.Declaration = long(1001) }, "declaration", "too_long"},
		{"jurisdiction", func(f *documentsettings.Fields) { f.Jurisdiction = long(101) }, "jurisdiction", "too_long"},
		{"name control", func(f *documentsettings.Fields) { f.SignatoryName = "a\nb" }, "signatory_name", "invalid_characters"},
		{"upi shape", func(f *documentsettings.Fields) { f.UPIID = "not-a-vpa" }, "upi_id", "invalid"},
		{"upi too long", func(f *documentsettings.Fields) { f.UPIID = long(252) + "@upi" }, "upi_id", "too_long"},
		{"qr without upi", func(f *documentsettings.Fields) { f.ShowUPIQR = true }, "upi_id", "required"},
		{"logo not an id", func(f *documentsettings.Fields) { f.LogoFileID = "x" }, "logo_file_id", "invalid_id"},
		{"signature not an id", func(f *documentsettings.Fields) { f.SignatureFileID = "x" }, "signature_file_id", "invalid_id"},
		{"bank not an id", func(f *documentsettings.Fields) { f.PrintBankAccountID = "x" }, "print_bank_account_id", "invalid_id"},
		{"unknown kind", labels("quotation", "Original"), "copy_labels.quotation", "invalid"},
		{"four labels", labels("invoice", "a", "b", "c", "d"), "copy_labels.invoice", "invalid"},
		{"empty label", labels("invoice", "a", " "), "copy_labels.invoice", "invalid"},
		{"long label", labels("invoice", long(41)), "copy_labels.invoice", "invalid"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, err := documentsettings.New(company)
			if err != nil {
				t.Fatal(err)
			}
			f := s.Fields()
			tc.set(&f)
			err = s.Replace(f, 0, by, at)
			fe, ok := fieldcheck.Of(err)
			if !ok || !errors.Is(err, documentsettings.ErrInvalid) {
				t.Fatalf("err = %v, want a field refusal", err)
			}
			if fe.Field != tc.field || fe.Code != tc.code {
				t.Errorf("refusal = %s/%s, want %s/%s", fe.Field, fe.Code, tc.field, tc.code)
			}
			if s.Version() != 0 {
				t.Errorf("version = %d after a refusal", s.Version())
			}
		})
	}
}

func TestDocumentSettings_ReplaceNormalises(t *testing.T) {
	t.Parallel()
	s, err := documentsettings.New(company)
	if err != nil {
		t.Fatal(err)
	}
	err = s.Replace(documentsettings.Fields{
		Phone: " 98765 43210 ", Email: " a@b.in ", UPIID: "kart.co@okaxis", ShowUPIQR: true,
		InvoiceTerms: "one\r\ntwo\n", LogoFileID: "01890000-0000-7000-8000-00000000000A",
		CopyLabels: map[string][]string{"invoice": {" Original "}, "packing-slip": {}},
	}, 0, by, at)
	if err != nil {
		t.Fatal(err)
	}
	f := s.Fields()
	if f.Phone != "+919876543210" || f.Email != "a@b.in" || f.InvoiceTerms != "one\ntwo" ||
		f.LogoFileID != "01890000-0000-7000-8000-00000000000a" || f.SignatoryTitle != "Authorised signatory" {
		t.Errorf("fields = %+v", f)
	}
	if !slices.Equal(f.CopyLabels["invoice"], []string{"Original"}) || len(f.CopyLabels["packing-slip"]) != 0 ||
		len(f.CopyLabels["credit-note"]) != 2 {
		t.Errorf("copy labels = %v", f.CopyLabels)
	}
	if s.Version() != 1 || s.UpdatedBy() != by || !s.UpdatedAt().Equal(at) {
		t.Errorf("version %d by %+v at %v", s.Version(), s.UpdatedBy(), s.UpdatedAt())
	}
	f.CopyLabels["invoice"][0] = "changed"
	if s.Fields().CopyLabels["invoice"][0] != "Original" {
		t.Error("Fields leaks the stored copy labels")
	}
}

func TestDocumentSettings_VersionConflict(t *testing.T) {
	t.Parallel()
	s, err := documentsettings.New(company)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Replace(documentsettings.Defaults(), 0, by, at); err != nil {
		t.Fatal(err)
	}
	if err := s.Replace(documentsettings.Defaults(), 0, by, at); !errors.Is(err, documentsettings.ErrVersionConflict) {
		t.Fatalf("err = %v, want ErrVersionConflict", err)
	}
	if s.Version() != 1 {
		t.Errorf("version = %d", s.Version())
	}
}

func TestDocumentSettings_CopyLabelsForAKind(t *testing.T) {
	t.Parallel()
	s, err := documentsettings.New(company)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.CopyLabels("invoice"); len(got) != 3 {
		t.Errorf("invoice = %v", got)
	}
	if got := s.CopyLabels("purchase-order"); got != nil {
		t.Errorf("a kind with no labels = %v", got)
	}
}
