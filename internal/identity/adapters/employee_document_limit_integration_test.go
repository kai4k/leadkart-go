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

// SQL-contract: the (uploaded_at DESC, id) keyset of the document list, ties included.
func TestEmployeeDocumentRepository_ListByMember_Keyset(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	repo := adapters.NewEmployeeDocumentRepository(pg.NewTransactor(pool))
	tid := seedTenant(t, adapters.NewTenantRepository(pool, pg.NewTransactor(pool))).ID()
	member := memberid.ID(ids.NewV7().String())
	tenant := tenancy.ID(tid.String())
	ctx, cancel := context.WithTimeout(tenancy.WithID(t.Context(), tenant), time.Minute)
	defer cancel()
	now := time.Now()
	for _, at := range []time.Time{now, now, now, now.Add(-time.Hour)} {
		d, err := employeedocument.New(employeedocument.Attach{
			ID: employeedocument.ID(ids.NewV7().String()), TenantID: tenant, Member: member,
			Kind: employeedocument.KindOther, Title: "Offer", FileID: ids.NewV7().String(), By: employeedocument.Author{MembershipID: member},
		}, employeedocument.File{Found: true, Purpose: employeedocument.Purpose, ContentType: "application/pdf", SizeBytes: 1}, at)
		if err != nil {
			t.Fatal(err)
		}
		if err := repo.Add(ctx, d); err != nil {
			t.Fatalf("Add: %v", err)
		}
	}
	all, err := repo.ListByMember(ctx, tenant, member, false, time.Time{}, "", 10)
	if err != nil || len(all) != 4 {
		t.Fatalf("ListByMember = %d, %v; want 4", len(all), err)
	}
	var at time.Time
	var after employeedocument.ID
	for i, want := range all {
		page, err := repo.ListByMember(ctx, tenant, member, false, at, after, 1)
		if err != nil || len(page) != 1 || page[0].State().ID != want.State().ID {
			t.Fatalf("page %d = %d documents, %v", i, len(page), err)
		}
		at, after = page[0].State().UploadedAt, page[0].State().ID
	}
}
