//go:build integration

package objectstore_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/objectstore"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// nolint:gochecknoglobals // canonical TestMain shared-fixture pattern
var sharedPG *pgtest.Container

func TestMain(m *testing.M) {
	code := pgtest.RunMain(m, pgtest.Config{}, func(c *pgtest.Container) { sharedPG = c })
	if err := goleak.Find(pgtest.GoleakOptions()...); err != nil && code == 0 {
		code = 1
	}
	os.Exit(code)
}

const (
	tenantA = "0190a000-0000-7000-8000-00000000000a"
)

func read(t *testing.T, s objectstore.Postgres, key string) string {
	t.Helper()
	r, size, err := s.Get(t.Context(), key)
	require.NoError(t, err)
	body, err := io.ReadAll(r)
	require.NoError(t, err)
	require.EqualValues(t, len(body), size)
	return string(body)
}

func TestPostgres_PutGetAndReplace(t *testing.T) {
	t.Parallel()
	tx := pg.NewTransactor(sharedPG.Pool(t))
	s := objectstore.NewPostgres(tx)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	doc, export := "t/"+tenantA+"/files/logo", "t/"+tenantA+"/exports/one"

	require.NoError(t, s.Put(ctx, doc, []byte("first"), "image/png"))
	require.ErrorIs(t, s.Put(ctx, doc, []byte("second"), "image/png"), objectstore.ErrObjectExists)
	assert.Equal(t, "first", read(t, s, doc))
	_, _, err := s.Get(ctx, "t/"+tenantA+"/files/missing")
	require.ErrorIs(t, err, objectstore.ErrObjectNotFound)
	require.Error(t, s.Put(ctx, "no-tenant", nil, "text/plain"))

	path := filepath.Join(t.TempDir(), "export.csv")
	for _, content := range []string{"attempt one", "attempt two"} {
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		require.NoError(t, s.PutFile(ctx, export, path, "text/csv"))
		assert.Equal(t, content, read(t, s, export))
	}

	// A key PutFile cannot clear, an upload's here, is not reported as written.
	require.ErrorIs(t, s.PutFile(ctx, doc, path, "text/csv"), objectstore.ErrObjectExists)
	assert.Equal(t, "first", read(t, s, doc))
}
