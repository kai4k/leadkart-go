//go:build integration

// arch-test:no-timeout-needed — per-test clone database + pgxpool conn timeouts bound execution.

package adapters_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// A company is not offered the listing of its own customer's number: not in browse, detail, the probe or a purchase. Another
// company still is, a lead the company bought stays its own, and a replayed older fact does not undo a corrected number.
func TestCustomerPhones_HideOwnCustomersListings(t *testing.T) {
	t.Parallel()
	f := newBrowseFixture(t)
	phones := adapters.NewCustomerPhones(f.pool, f.tx)
	theirs, _ := f.seed(seedSpec{mobile: "+919800011111"})
	bought, _ := f.seed(seedSpec{mobile: "+919800022222"})
	plain, _ := f.seed(seedSpec{mobile: "+919800033333"})
	seller, other := newTenant(), newTenant()
	f.buy(bought, seller)

	first, second := ids.NewV7().String(), ids.NewV7().String()
	record := func(at time.Time, customers ...command.CustomerPhone) {
		t.Helper()
		if err := phones.Record(t.Context(), seller, customers, at); err != nil {
			t.Fatalf("record: %v", err)
		}
	}
	record(nowUTC(), command.CustomerPhone{CrmLeadID: first, PhoneE164: "+919800011111"}, command.CustomerPhone{CrmLeadID: second, PhoneE164: "+919800022222"})
	record(nowUTC().Add(-time.Hour), command.CustomerPhone{CrmLeadID: first, PhoneE164: "+919800033333"}) // older: ignored

	for name, c := range map[string]struct {
		tenant platformlead.TenantID
		id     platformlead.ID
		hidden bool
	}{
		"own customer":               {seller, theirs, true},
		"own customer, other buyer":  {other, theirs, false},
		"bought before it converted": {seller, bought, false},
		"replayed older number":      {seller, plain, false},
	} {
		if got, err := phones.HidesLead(t.Context(), c.tenant, c.id); err != nil || got != c.hidden {
			t.Fatalf("%s: hidden = %v, %v; want %v", name, got, err, c.hidden)
		}
		if got, err := f.reader.MarketplaceLeadVisible(t.Context(), c.tenant, c.id); err != nil || got == c.hidden {
			t.Fatalf("%s: visible = %v, %v", name, got, err)
		}
		if _, err := f.reader.GetMarketplaceLead(t.Context(), c.tenant, c.id); errors.Is(err, platformlead.ErrNotFound) != c.hidden {
			t.Fatalf("%s: detail err = %v", name, err)
		}
	}
	if rows := f.browse(seller, newestDesc, query.MarketplaceFilter{}); contains(rows, theirs) || !contains(rows, plain) {
		t.Fatalf("the company sees %v", idsOf(rows))
	}
	if rows := f.browse(other, newestDesc, query.MarketplaceFilter{}); !contains(rows, theirs) {
		t.Fatalf("another company sees %v", idsOf(rows))
	}
}
