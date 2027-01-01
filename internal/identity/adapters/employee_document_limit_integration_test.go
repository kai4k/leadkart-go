//go:build integration

package adapters_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/employeedocument"
)

// SQL-contract: the per-member advisory lock and count inside the insert's transaction.
func TestEmployeeDocumentRepository_Add_HoldsTheLimit(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	repo := adapters.NewEmployeeDocumentRepository(pg.NewTransactor(pool))
	tid := seedTenant(t, adapters.NewTenantRepository(pool, pg.NewTransactor(pool))).ID()
	member := memberid.ID(ids.NewV7().String())
	ctx, cancel := context.WithTimeout(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), time.Minute)
	defer cancel()
	add := func() error {
		d, err := employeedocument.New(employeedocument.Attach{
			ID: employeedocument.ID(ids.NewV7().String()), TenantID: tenancy.ID(tid.String()), Member: member,
			Kind: employeedocument.KindOther, Title: "Offer", FileID: ids.NewV7().String(), By: employeedocument.Author{MembershipID: member},
		}, employeedocument.File{Found: true, Purpose: employeedocument.Purpose, ContentType: "application/pdf", SizeBytes: 1}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return repo.Add(ctx, d)
	}
	// One short of the limit, then several at once: exactly one may take the last place.
	for range employeedocument.MaxActive - 1 {
		if err := add(); err != nil {
			t.Fatalf("Add: %v", err)
		}
	}
	const racers = 5
	got := make(chan error, racers)
	for range racers {
		go func() { got <- add() }()
	}
	taken := 0
	for range racers {
		switch err := <-got; {
		case err == nil:
			taken++
		case !errors.Is(err, employeedocument.ErrTooMany):
			t.Fatalf("Add: %v", err)
		}
	}
	if taken != 1 {
		t.Fatalf("%d of %d concurrent adds took the last place, want 1", taken, racers)
	}
}
