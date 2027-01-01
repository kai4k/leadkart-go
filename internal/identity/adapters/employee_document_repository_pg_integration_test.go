//go:build integration

// arch-test:no-synctest — a real Postgres can't be virtualised by synctest.

package adapters_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/employeedocument"
)

// SQL-contract: attaches at the same time cannot take a member past the limit.
func TestEmployeeDocumentRepository_ConcurrentAddsStopAtTheLimit(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	tn := seedTenant(t, adapters.NewTenantRepository(pool, tx))
	repo := adapters.NewEmployeeDocumentRepository(tx)
	member := memberid.ID(ids.NewV7().String())
	add := func() error {
		d, err := employeedocument.New(employeedocument.Attach{
			ID: employeedocument.ID(ids.NewV7().String()), TenantID: tn.ID(), Member: member,
			Kind: employeedocument.KindPAN, Title: "PAN", FileID: ids.NewV7().String(),
			By: employeedocument.Author{MembershipID: memberid.ID(ids.NewV7().String())},
		}, employeedocument.File{Purpose: employeedocument.Purpose, ContentType: "application/pdf", SizeBytes: 1, Found: true}, testNow)
		if err != nil {
			return err
		}
		return repo.Add(ctx, d)
	}
	for range employeedocument.MaxActive - 1 {
		if err := add(); err != nil {
			t.Fatalf("fill: %v", err)
		}
	}
	const racers = 8
	errs := make([]error, racers)
	var wg sync.WaitGroup
	for i := range racers {
		wg.Go(func() { errs[i] = add() })
	}
	wg.Wait()
	attached := 0
	for _, err := range errs {
		switch {
		case err == nil:
			attached++
		case !errors.Is(err, employeedocument.ErrTooMany):
			t.Fatalf("add: %v", err)
		}
	}
	if attached != 1 {
		t.Fatalf("attached %d documents into one free place", attached)
	}
}
