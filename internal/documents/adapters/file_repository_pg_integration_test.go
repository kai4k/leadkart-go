//go:build integration

// SQL-CONTRACT COVERAGE for this file: the files table round-trips both kinds of author (a nil
// author column is NULL under documents_files_uploader_check) and RLS hides another company's row.
//
// arch-test:no-timeout-needed — every statement runs on t.Context() against a local container.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/documents/adapters"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

func TestFileRepository_RoundTripsPerCompany(t *testing.T) {
	t.Parallel()
	repo := adapters.NewFileRepository(pg.NewTransactor(sharedPG.Pool(t)))
	tid, other := tenant.ID(uuid.NewString()), tenant.ID(uuid.NewString())
	for _, author := range []file.Author{
		{MembershipID: membership.ID(uuid.NewString())},
		{OperatorPersonID: uuid.NewString()},
	} {
		f, err := file.New(file.ID(uuid.NewString()), tid, file.PurposeLetterheadLogo, []byte("pixels"), 30, 20, "logo.png",
			author, time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC))
		require.NoError(t, err)
		require.NoError(t, repo.Add(t.Context(), f))

		got, err := repo.GetByID(t.Context(), tid, f.ID())
		require.NoError(t, err)
		require.Equal(t, f, got)

		_, err = repo.GetByID(t.Context(), other, f.ID())
		require.ErrorIs(t, err, file.ErrNotFound)
	}
}
