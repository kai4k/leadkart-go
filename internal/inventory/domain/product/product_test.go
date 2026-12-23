package product_test

import (
	"errors"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
	"time"
)

// fixedNow is the deterministic clock value passed to all product factories and mutators.
var fixedNow = time.Date(2026, 5, 24, 12, 0, 0, 0, time.UTC)

// freshIDs returns a fresh random Product ID, Tenant ID, and Actor ID.
func freshIDs(t *testing.T) (product.ID, tenancy.ID, memberid.ID) {
	t.Helper()
	return product.ID(ids.NewV7().String()),
		tenancy.ID(ids.NewV7().String()),
		memberid.ID(ids.NewV7().String())
}

// validSpec returns a baseline-valid Spec for tests that do not exercise validation.
func validSpec() product.Spec {
	return product.Spec{
		SKU:          "AMOX-500",
		Name:         "Amoxicillin 500 mg",
		DosageForm:   "Capsule",
		PackSize:     "10x10",
		HSNCode:      "30049099",
		GSTRateBps:   500, // 5%
		Manufacturer: "Acme Pharma",
	}
}

func freshProduct(t *testing.T) *product.Product {
	t.Helper()
	pid, tid, actor := freshIDs(t)
	p, err := product.New(pid, tid, actor, validSpec(), fixedNow)
	if err != nil {
		t.Fatalf("product.New: %v", err)
	}
	// Drain the creation event so test assertions target only subsequent events.
	_ = p.PullEvents()
	return p
}

func TestNew_HappyPath_SetsFieldsAndEmitsCreated(t *testing.T) {
	t.Parallel()
	pid, tid, actor := freshIDs(t)
	p, err := product.New(pid, tid, actor, validSpec(), fixedNow)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if p.ID() != pid || p.TenantID() != tid {
		t.Fatalf("ids: got (%q,%q) want (%q,%q)", p.ID(), p.TenantID(), pid, tid)
	}
	if p.SKU() != "AMOX-500" || p.Name() != "Amoxicillin 500 mg" {
		t.Fatalf("sku/name: %q %q", p.SKU(), p.Name())
	}
	if bps, ok := p.GSTRateBps(); !ok || bps != 500 || p.HSNCode() != "30049099" {
		t.Fatalf("hsn/gst: %q %d %v", p.HSNCode(), bps, ok)
	}
	if !p.IsActive() {
		t.Fatal("IsActive: want true on construction")
	}
	if p.CreatedAt().IsZero() {
		t.Fatal("CreatedAt zero")
	}
	if p.UpdatedAt() != p.CreatedAt() {
		t.Fatal("UpdatedAt should equal CreatedAt on construction")
	}
	evs := p.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("events: got %d want 1", len(evs))
	}
	created, ok := evs[0].(product.Registered)
	if !ok {
		t.Fatalf("event type: got %T", evs[0])
	}
	if created.ActorID != actor {
		t.Fatalf("actor: got %q want %q", created.ActorID, actor)
	}
}

func TestNew_TrimsAndNormalizesSKU(t *testing.T) {
	t.Parallel()
	pid, tid, actor := freshIDs(t)
	spec := validSpec()
	spec.SKU = "  amox-500  "
	spec.Name = " Amoxicillin "
	p, err := product.New(pid, tid, actor, spec, fixedNow)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// SKU is upper-cased and trimmed for case-insensitive uniqueness.
	if p.SKU() != "AMOX-500" {
		t.Fatalf("SKU normalisation: got %q want AMOX-500", p.SKU())
	}
	if p.Name() != "Amoxicillin" {
		t.Fatalf("Name trim: %q", p.Name())
	}
}

func TestNew_InvalidInputs(t *testing.T) {
	t.Parallel()
	pid, tid, actor := freshIDs(t)
	cases := []struct {
		name  string
		mut   func(s *product.Spec)
		zeroP bool
		zeroT bool
		zeroA bool
	}{
		{name: "zero id", zeroP: true},
		{name: "zero tenant", zeroT: true},
		{name: "zero actor", zeroA: true},
		{name: "empty sku", mut: func(s *product.Spec) { s.SKU = "" }},
		{name: "sku too long", mut: func(s *product.Spec) { s.SKU = strings.Repeat("a", 65) }},
		{name: "empty name", mut: func(s *product.Spec) { s.Name = "" }},
		{name: "name too long", mut: func(s *product.Spec) { s.Name = strings.Repeat("a", 201) }},
		{name: "empty dosage form", mut: func(s *product.Spec) { s.DosageForm = "" }},
		{name: "empty pack size", mut: func(s *product.Spec) { s.PackSize = "" }},
		{name: "hsn too short", mut: func(s *product.Spec) { s.HSNCode = "300" }},
		{name: "hsn too long", mut: func(s *product.Spec) { s.HSNCode = "30049099XX" }},
		{name: "hsn non-numeric", mut: func(s *product.Spec) { s.HSNCode = "3004XYZX" }},
		{name: "gst negative", mut: func(s *product.Spec) { s.GSTRateBps = -1 }},
		{name: "gst too high", mut: func(s *product.Spec) { s.GSTRateBps = 10001 }},
		// GST 2.0 is the only rule: 0, 5, 18 or 40%; the retired 12% and 28% are refused like any other rate
		{name: "gst retired 12%", mut: func(s *product.Spec) { s.GSTRateBps = 1200 }},
		{name: "gst retired 28%", mut: func(s *product.Spec) { s.GSTRateBps = 2800 }},
		{name: "gst over 40%", mut: func(s *product.Spec) { s.GSTRateBps = 4001 }},
		{name: "manufacturer too long", mut: func(s *product.Spec) { s.Manufacturer = strings.Repeat("a", 201) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := validSpec()
			if tc.mut != nil {
				tc.mut(&spec)
			}
			id := pid
			tid := tid
			a := actor
			if tc.zeroP {
				id = product.ID("")
			}
			if tc.zeroT {
				tid = tenancy.ID("")
			}
			if tc.zeroA {
				a = memberid.ID("")
			}
			if _, err := product.New(id, tid, a, spec, fixedNow); !errors.Is(err, product.ErrInvalid) {
				t.Fatalf("want ErrInvalid, got %v", err)
			}
		})
	}
}

func TestUpdate_PartialUpdate_EmitsUpdatedEventWithChangedFields(t *testing.T) {
	t.Parallel()
	p := freshProduct(t)
	createdAt := p.CreatedAt()
	actor := memberid.ID(ids.NewV7().String())
	if err := p.Update(actor, product.UpdateSpec{
		Name:       strPtr("Amoxicillin 500 mg Capsules"),
		GSTRateBps: intPtr(1800),
	}, fixedNow.Add(time.Second)); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if p.Name() != "Amoxicillin 500 mg Capsules" {
		t.Fatalf("Name not updated: %q", p.Name())
	}
	if bps, _ := p.GSTRateBps(); bps != 1800 {
		t.Fatalf("GST not updated: %d", bps)
	}
	if p.UpdatedAt().Before(createdAt) {
		t.Fatalf("UpdatedAt regressed: %v vs %v", p.UpdatedAt(), createdAt)
	}
	evs := p.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("events: got %d want 1", len(evs))
	}
	upd, ok := evs[0].(product.UpdatedEvent)
	if !ok {
		t.Fatalf("type: %T", evs[0])
	}
	if upd.ActorID != actor {
		t.Fatalf("actor: got %q want %q", upd.ActorID, actor)
	}
	if len(upd.ChangedFields) != 2 {
		t.Fatalf("changed fields: %v", upd.ChangedFields)
	}
	gotChanged := map[string]bool{}
	for _, f := range upd.ChangedFields {
		gotChanged[f] = true
	}
	if !gotChanged["name"] || !gotChanged["gst_rate_bps"] {
		t.Fatalf("changed fields not equal: %v", upd.ChangedFields)
	}
}

func TestUpdate_NoOp_NoEvent(t *testing.T) {
	t.Parallel()
	p := freshProduct(t)
	actor := memberid.ID(ids.NewV7().String())
	// All-nil spec = no-op.
	if err := p.Update(actor, product.UpdateSpec{}, fixedNow); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if len(p.PullEvents()) != 0 {
		t.Fatal("no-op update should emit no event")
	}
}

func TestUpdate_SameValue_NoEvent(t *testing.T) {
	t.Parallel()
	p := freshProduct(t)
	actor := memberid.ID(ids.NewV7().String())
	same := p.Name()
	if err := p.Update(actor, product.UpdateSpec{Name: &same}, fixedNow); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if len(p.PullEvents()) != 0 {
		t.Fatal("same-value update should emit no event")
	}
}

func TestUpdate_RejectsInvalidField(t *testing.T) {
	t.Parallel()
	p := freshProduct(t)
	actor := memberid.ID(ids.NewV7().String())
	bad := ""
	if err := p.Update(actor, product.UpdateSpec{Name: &bad}, fixedNow); !errors.Is(err, product.ErrInvalid) {
		t.Fatalf("want ErrInvalid, got %v", err)
	}
	for _, rate := range []int{1200, 2800, 4001} {
		if err := p.Update(actor, product.UpdateSpec{GSTRateBps: intPtr(rate)}, fixedNow); !errors.Is(err, product.ErrInvalid) {
			t.Fatalf("rate %d: want ErrInvalid, got %v", rate, err)
		}
	}
	if bps, _ := p.GSTRateBps(); bps != 500 {
		t.Fatalf("a refused rate changed the product to %d", bps)
	}
}

func TestUpdate_RejectsZeroActor(t *testing.T) {
	t.Parallel()
	p := freshProduct(t)
	n := "X"
	if err := p.Update(memberid.ID(""), product.UpdateSpec{Name: &n}, fixedNow); !errors.Is(err, product.ErrInvalid) {
		t.Fatalf("want ErrInvalid, got %v", err)
	}
}

// ADR 0073: a product goes inactive and active again, never deleted. Each transition emits its
// own event once; repeating it is a no-op with no event.
func TestDeactivate_EmitsDeactivatedEventOnce(t *testing.T) {
	t.Parallel()
	p := freshProduct(t)
	actor := memberid.ID(ids.NewV7().String())
	if err := p.Deactivate(actor, fixedNow); err != nil {
		t.Fatalf("Deactivate: %v", err)
	}
	if p.IsActive() {
		t.Fatal("IsActive should be false after Deactivate")
	}
	evs := p.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("event count: got %d want 1", len(evs))
	}
	if ev, ok := evs[0].(product.DeactivatedEvent); !ok || ev.ActorID != actor {
		t.Fatalf("event: %T %+v (want DeactivatedEvent by the actor)", evs[0], evs[0])
	}
	if err := p.Deactivate(actor, fixedNow); err != nil {
		t.Fatalf("second Deactivate: %v", err)
	}
	if len(p.PullEvents()) != 0 {
		t.Fatal("second Deactivate on an inactive product should be a no-op")
	}
}

func TestActivate_EmitsActivatedEventOnceAndIsANoOpWhenActive(t *testing.T) {
	t.Parallel()
	p := freshProduct(t)
	actor := memberid.ID(ids.NewV7().String())
	if err := p.Activate(actor, fixedNow); err != nil {
		t.Fatalf("Activate on an active product: %v", err)
	}
	if len(p.PullEvents()) != 0 {
		t.Fatal("Activate on an active product should be a no-op")
	}
	if err := p.Deactivate(actor, fixedNow); err != nil {
		t.Fatalf("Deactivate: %v", err)
	}
	_ = p.PullEvents()
	if err := p.Activate(actor, fixedNow); err != nil {
		t.Fatalf("Activate: %v", err)
	}
	if !p.IsActive() {
		t.Fatal("re-activation failed")
	}
	evs := p.PullEvents()
	if len(evs) != 1 {
		t.Fatalf("events: got %d want 1", len(evs))
	}
	if _, ok := evs[0].(product.ActivatedEvent); !ok {
		t.Fatalf("event: %T (want ActivatedEvent)", evs[0])
	}
}

func TestDeactivateAndActivate_RequireAnActor(t *testing.T) {
	t.Parallel()
	p := freshProduct(t)
	if err := p.Deactivate(memberid.ID(""), fixedNow); !errors.Is(err, product.ErrInvalid) {
		t.Fatalf("Deactivate without actor: %v, want ErrInvalid", err)
	}
	if err := p.Activate(memberid.ID(""), fixedNow); !errors.Is(err, product.ErrInvalid) {
		t.Fatalf("Activate without actor: %v, want ErrInvalid", err)
	}
}

// An inactive product is still readable and editable: only new batches are refused (at the
// handler), the aggregate itself keeps working.
func TestUpdate_StillWorksOnAnInactiveProduct(t *testing.T) {
	t.Parallel()
	p := freshProduct(t)
	actor := memberid.ID(ids.NewV7().String())
	if err := p.Deactivate(actor, fixedNow); err != nil {
		t.Fatalf("Deactivate: %v", err)
	}
	n := "Renamed while inactive"
	if err := p.Update(actor, product.UpdateSpec{Name: &n}, fixedNow); err != nil {
		t.Fatalf("Update on an inactive product: %v", err)
	}
}

func TestUnmarshalFromDB_DoesNotEmitEvents(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(ids.NewV7().String())
	pid := product.ID(ids.NewV7().String())
	p := product.UnmarshalFromDB(product.Snapshot{
		ID:       pid,
		TenantID: tid,
		SKU:      "X-1",
		Name:     "Stored Product",
		IsActive: true,
	})
	if p.ID() != pid {
		t.Fatal("id round-trip")
	}
	if len(p.PullEvents()) != 0 {
		t.Fatal("UnmarshalFromDB must not emit events")
	}
}

func strPtr(s string) *string { return &s }
func intPtr(i int) *int       { return &i }

// I7: the Product domain uses the one HSN rule (hsn.go): trimmed, ASCII
// digits only, 4, 6 or 8 of them, leading zero allowed.
func TestNew_HSNRule(t *testing.T) {
	t.Parallel()
	cases := []struct {
		hsn  string
		want string // "" means refused
	}{
		{"3004", "3004"}, {"300410", "300410"}, {"30041020", "30041020"},
		{"0402", "0402"}, {"04021010", "04021010"}, // chapters 01-09 are real
		{" 3004 ", "3004"},                                                    // trimmed
		{"30041", ""}, {"3004102", ""}, {"300410200", ""}, {"3004102000", ""}, // 5, 7, 9, 10 digits passed before
		{"300", ""}, {"30", ""}, {"3004XYZX", ""}, {"30 04", ""},
	}
	for _, tc := range cases {
		t.Run(tc.hsn, func(t *testing.T) {
			t.Parallel()
			pid, tid, actor := freshIDs(t)
			spec := validSpec()
			spec.HSNCode = tc.hsn
			p, err := product.New(pid, tid, actor, spec, fixedNow)
			if tc.want == "" {
				if !errors.Is(err, product.ErrInvalid) {
					t.Fatalf("HSN %q: want ErrInvalid, got %v", tc.hsn, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("HSN %q: %v", tc.hsn, err)
			}
			if p.HSNCode() != tc.want {
				t.Fatalf("HSN %q stored as %q, want %q", tc.hsn, p.HSNCode(), tc.want)
			}
		})
	}
}

// The reorder level and the expiry-alert threshold have a ceiling: both are
// int columns, and the threshold is added to a date by the expiry scan. A
// value above the ceiling used to pass the aggregate and fail (or wrap) at the
// column.
func TestNewAndUpdate_ReorderLevelAndThresholdCeilings(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		reorder   int
		threshold int
		wantErr   bool
	}{
		{"at the ceilings", 2147483647, 36500, false},
		{"reorder level over the column", 2147483648, 90, true},
		{"threshold over 100 years", 0, 36501, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			pid, tid, actor := freshIDs(t)
			spec := validSpec()
			spec.ReorderLevel, spec.ExpiryAlertThresholdDays = c.reorder, c.threshold
			_, err := product.New(pid, tid, actor, spec, fixedNow)
			if got := errors.Is(err, product.ErrInvalid); got != c.wantErr {
				t.Fatalf("New: err %v, want ErrInvalid=%v", err, c.wantErr)
			}

			p := freshProduct(t)
			err = p.Update(actor, product.UpdateSpec{
				ReorderLevel: intPtr(c.reorder), ExpiryAlertThresholdDays: intPtr(c.threshold),
			}, fixedNow)
			if got := errors.Is(err, product.ErrInvalid); got != c.wantErr {
				t.Fatalf("Update: err %v, want ErrInvalid=%v", err, c.wantErr)
			}
			if c.wantErr && (p.ReorderLevel() != 0 || p.ExpiryAlertThresholdDays() != 0) {
				t.Fatalf("a refused update changed the product: reorder %d threshold %d", p.ReorderLevel(), p.ExpiryAlertThresholdDays())
			}
		})
	}
}

// dev is n Devanagari letters: n characters, 3n bytes of UTF-8.
func dev(n int) string { return strings.Repeat("क", n) }

// M2: the product columns are limited by a CHECK on length(), which counts
// CHARACTERS. The domain used to count BYTES, so a Hindi name of 67 letters (201
// bytes) was refused although the column takes 200 letters. Every field accepts
// a Devanagari value AT its limit and refuses one character more.
func TestProduct_LimitsCountCharactersNotBytes(t *testing.T) {
	t.Parallel()
	for field, c := range map[string]struct {
		max  int
		edit func(*product.Spec, string)
	}{
		"sku":              {product.SKUMaxLength, func(s *product.Spec, v string) { s.SKU = v }},
		"name":             {product.NameMaxLength, func(s *product.Spec, v string) { s.Name = v }},
		"dosage_form":      {product.DosageFormMaxLength, func(s *product.Spec, v string) { s.DosageForm = v }},
		"pack_size":        {product.PackSizeMaxLength, func(s *product.Spec, v string) { s.PackSize = v }},
		"manufacturer":     {product.ManufacturerMaxLen, func(s *product.Spec, v string) { s.Manufacturer = v }},
		"product_category": {product.ProductCategoryMaxLength, func(s *product.Spec, v string) { s.ProductCategory = v }},
	} {
		pid, tid, actor := freshIDs(t)
		spec := validSpec()
		c.edit(&spec, dev(c.max))
		if _, err := product.New(pid, tid, actor, spec, fixedNow); err != nil {
			t.Errorf("%s: %d Devanagari characters (%d bytes) must be accepted: %v", field, c.max, 3*c.max, err)
		}
		c.edit(&spec, dev(c.max+1))
		_, err := product.New(pid, tid, actor, spec, fixedNow)
		te, ok := textlimit.Of(err)
		if !errors.Is(err, product.ErrInvalid) || !ok || te.Field != field || te.Unit != textlimit.UnitChars || te.Max != c.max {
			t.Errorf("%s: %d characters must be refused as too long in characters, got %v", field, c.max+1, err)
		}
	}

	// The partial update applies the same unit.
	for field, c := range map[string]struct {
		max  int
		spec func(string) product.UpdateSpec
	}{
		"name":             {product.NameMaxLength, func(v string) product.UpdateSpec { return product.UpdateSpec{Name: &v} }},
		"manufacturer":     {product.ManufacturerMaxLen, func(v string) product.UpdateSpec { return product.UpdateSpec{Manufacturer: &v} }},
		"product_category": {product.ProductCategoryMaxLength, func(v string) product.UpdateSpec { return product.UpdateSpec{ProductCategory: &v} }},
	} {
		_, _, actor := freshIDs(t)
		if err := freshProduct(t).Update(actor, c.spec(dev(c.max)), fixedNow); err != nil {
			t.Errorf("update %s: %d Devanagari characters must be accepted: %v", field, c.max, err)
		}
		err := freshProduct(t).Update(actor, c.spec(dev(c.max+1)), fixedNow)
		if te, ok := textlimit.Of(err); !errors.Is(err, product.ErrInvalid) || !ok || te.Field != field || te.Unit != textlimit.UnitChars {
			t.Errorf("update %s: %d characters must be refused, got %v", field, c.max+1, err)
		}
	}
}

// A blank field is filled (Fill), never corrected: a correction naming one is refused whole.
func TestProduct_Correct_RefusesUnsetFields(t *testing.T) {
	t.Parallel()
	id, tid, actor := freshIDs(t)
	p, err := product.NewImported(id, tid, actor, uuid.Nil,
		bulkimport.Origin{ImportID: uuid.New(), SourceKey: "k1"}, product.ImportSpec{SKU: "IMP-1", Name: "Imported"}, fixedNow)
	require.NoError(t, err)
	p.PullEvents()
	text, hsn := "10x10", "3004"

	err = p.Correct(actor, product.Correction{HSNCode: &hsn, PackSize: &text, DosageForm: &text}, "typed wrong", fixedNow)

	require.ErrorIs(t, err, completeness.ErrNotSet)
	var unset *completeness.NotSetError
	require.ErrorAs(t, err, &unset)
	require.Equal(t, completeness.KindProduct, unset.Kind)
	require.ElementsMatch(t, []string{product.FieldDosageForm, product.FieldPackSize, product.FieldHSNCode}, unset.Fields)
	require.Empty(t, p.HSNCode())
	require.Empty(t, p.PullEvents())
}

func importedNaming(t *testing.T, key, printed string) *product.Product {
	t.Helper()
	id, tid, actor := freshIDs(t)
	p, err := product.NewImported(id, tid, actor, uuid.Nil, testOrigin(),
		product.ImportSpec{SKU: "1001", Name: "X", Manufacturer: printed, PendingMakerKey: key}, fixedNow)
	require.NoError(t, err)
	_ = p.PullEvents()
	return p
}

func TestLinkMaker_LinksWhenTheKeyIsPending(t *testing.T) {
	t.Parallel()
	p := importedNaming(t, "SUP-1", "")
	require.Equal(t, "SUP-1", p.PendingMakerKey())
	_, _, by := freshIDs(t)
	changed, err := p.LinkMaker("SUP-1", "  Acme Labs ", by, fixedNow)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "Acme Labs", p.Manufacturer())
	require.Empty(t, p.PendingMakerKey())
	evs := p.PullEvents()
	require.Len(t, evs, 1)
	ev := evs[0].(product.UpdatedEvent)
	require.Equal(t, []string{"manufacturer"}, ev.ChangedFields)
	require.Equal(t, by, ev.ActorID)
}

func TestLinkMaker_TakesTheSupplierNameOverThePrintedText(t *testing.T) {
	t.Parallel()
	p := importedNaming(t, "SUP-1", "acme")
	changed, err := p.LinkMaker("SUP-1", "Acme Labs", "", fixedNow)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "Acme Labs", p.Manufacturer())
}

func TestLinkMaker_IsIdempotent(t *testing.T) {
	t.Parallel()
	p := importedNaming(t, "SUP-1", "")
	_, err := p.LinkMaker("SUP-1", "Acme Labs", "", fixedNow)
	require.NoError(t, err)
	_ = p.PullEvents()
	changed, err := p.LinkMaker("SUP-1", "Acme Labs", "", fixedNow)
	require.NoError(t, err)
	require.False(t, changed)
	require.Empty(t, p.PullEvents(), "a redelivery changes and records nothing")
}

func TestLinkMaker_AWrongKeyIsANoOp(t *testing.T) {
	t.Parallel()
	p := importedNaming(t, "SUP-1", "printed")
	changed, err := p.LinkMaker("SUP-2", "Other", "", fixedNow)
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, "printed", p.Manufacturer())
	require.Equal(t, "SUP-1", p.PendingMakerKey())
	require.Empty(t, p.PullEvents())
}

func TestLinkMaker_NeverOverwritesAMakerSetByHand(t *testing.T) {
	t.Parallel()
	p := importedNaming(t, "SUP-1", "")
	_, _, editor := freshIDs(t)
	require.NoError(t, p.Update(editor, product.UpdateSpec{Manufacturer: ptr("Hand Made Pharma")}, fixedNow))
	require.Empty(t, p.PendingMakerKey(), "a hand edit settles the maker for good")
	_ = p.PullEvents()
	changed, err := p.LinkMaker("SUP-1", "Acme Labs", "", fixedNow)
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, "Hand Made Pharma", p.Manufacturer())
}

func TestLinkMaker_AProductMadeByHandHasNoPendingKey(t *testing.T) {
	t.Parallel()
	p := importedNaming(t, "", "")
	changed, err := p.LinkMaker("SUP-1", "Acme", "", fixedNow)
	require.NoError(t, err)
	require.False(t, changed)
}

func TestLinkMaker_RefusesANameTooLong(t *testing.T) {
	t.Parallel()
	p := importedNaming(t, "SUP-1", "")
	_, err := p.LinkMaker("SUP-1", repeat("a", product.ManufacturerMaxLen+1), "", fixedNow)
	require.ErrorIs(t, err, product.ErrInvalid)
	require.Equal(t, "SUP-1", p.PendingMakerKey())
}

func TestImport_PendingMakerKeyIsBounded(t *testing.T) {
	t.Parallel()
	id, tid, actor := freshIDs(t)
	_, err := product.NewImported(id, tid, actor, uuid.Nil, testOrigin(),
		product.ImportSpec{SKU: "1001", Name: "X", PendingMakerKey: repeat("k", 201)}, fixedNow)
	require.ErrorIs(t, err, product.ErrInvalid)
}

func repeat(s string, n int) string { return strings.Repeat(s, n) }

func TestUpdate_AnEditThatLeavesTheMakerAloneKeepsTheWait(t *testing.T) {
	t.Parallel()
	p := importedNaming(t, "SUP-1", "")
	_, _, editor := freshIDs(t)
	require.NoError(t, p.Update(editor, product.UpdateSpec{Name: ptr("Renamed"), Manufacturer: ptr("")}, fixedNow))
	require.Equal(t, "SUP-1", p.PendingMakerKey(), "a form that sends the maker unchanged is no hand edit of it")
}

func TestNormaliseImport_AMakerKeyThatNamesNoSupplierIsDroppedSilently(t *testing.T) {
	t.Parallel()
	spec, notes := product.NormaliseImport(product.ImportSpec{SKU: "1", Name: "X", PendingMakerKey: repeat("k", 201)})
	require.Empty(t, spec.PendingMakerKey)
	require.Empty(t, notes)
	spec, _ = product.NormaliseImport(product.ImportSpec{SKU: "1", Name: "X", PendingMakerKey: " S1 "})
	require.Equal(t, "S1", spec.PendingMakerKey)
}

// M1: every text field of a product refuses U+0000 (a text column cannot hold
// it; the insert used to fail as a 500). The refusal is ErrInvalid, which the
// route answers as 422 validation_failed, and it names the field.
func TestProduct_NULInTextIsRefused(t *testing.T) {
	t.Parallel()
	const nul = "bad\x00value"
	for field, edit := range map[string]func(*product.Spec){
		"sku":          func(s *product.Spec) { s.SKU = nul },
		"name":         func(s *product.Spec) { s.Name = nul },
		"dosage_form":  func(s *product.Spec) { s.DosageForm = nul },
		"pack_size":    func(s *product.Spec) { s.PackSize = nul },
		"manufacturer": func(s *product.Spec) { s.Manufacturer = nul },
	} {
		pid, tid, actor := freshIDs(t)
		spec := validSpec()
		edit(&spec)
		_, err := product.New(pid, tid, actor, spec, fixedNow)
		te, ok := textlimit.Of(err)
		if !errors.Is(err, product.ErrInvalid) || !ok || te.Field != field || !te.NUL {
			t.Fatalf("%s: want ErrInvalid naming the field, got %v", field, err)
		}
	}
	for field, spec := range map[string]product.UpdateSpec{
		"name":         {Name: strPtr(nul)},
		"manufacturer": {Manufacturer: strPtr(nul)},
	} {
		p := freshProduct(t)
		_, _, actor := freshIDs(t)
		err := p.Update(actor, spec, fixedNow)
		te, ok := textlimit.Of(err)
		if !errors.Is(err, product.ErrInvalid) || !ok || te.Field != field || !te.NUL {
			t.Fatalf("update %s: want ErrInvalid naming the field, got %v", field, err)
		}
		if len(p.PullEvents()) != 0 {
			t.Fatalf("update %s: a refused update emitted an event", field)
		}
	}
}

// testOrigin is the provenance of one imported record: a fresh import and a source key of its own.
func testOrigin() bulkimport.Origin {
	return bulkimport.Origin{ImportID: uuid.New(), SourceKey: uuid.NewString()}
}
