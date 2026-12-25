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

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/adapters"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
)

func TestFileRepository_RoundTripsPerCompany(t *testing.T) {
	t.Parallel()
	repo := adapters.NewFileRepository(pg.NewTransactor(sharedPG.Pool(t)))
	tid, other := tenancy.ID(uuid.NewString()), tenancy.ID(uuid.NewString())
	for _, author := range []file.Author{
		{MembershipID: memberid.ID(uuid.NewString())},
		{OperatorPersonID: uuid.NewString()},
	} {
		f, err := file.New(file.ID(uuid.NewString()), tid, file.PurposeLetterheadLogo, file.Kept{Bytes: []byte("pixels"), ContentType: file.ContentTypePNG, Width: 30, Height: 20}, "logo.png",
			author, time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC))
		require.NoError(t, err)
		require.NoError(t, repo.Add(t.Context(), f, []byte("pixels")))

		got, err := repo.GetByID(t.Context(), tid, f.ID())
		require.NoError(t, err)
		require.Equal(t, f, got)

		_, err = repo.GetByID(t.Context(), other, f.ID())
		require.ErrorIs(t, err, file.ErrNotFound)

		content, err := repo.GetContent(t.Context(), tid, f.ID())
		require.NoError(t, err)
		require.Equal(t, "pixels", string(content))
		_, err = repo.GetContent(t.Context(), other, f.ID())
		require.ErrorIs(t, err, file.ErrNotFound)
	}
}
