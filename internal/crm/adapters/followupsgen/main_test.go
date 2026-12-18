package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// The two generated files are exactly what the spec renders: nobody edits them by hand.
func TestGeneratedFilesAreCurrent(t *testing.T) {
	t.Parallel()
	sql, err := spec.SQL()
	require.NoError(t, err)
	args, err := spec.GoArgs()
	require.NoError(t, err)
	for path, want := range map[string]string{
		filepath.Join("..", "sql", "crm_follow_ups.sql"): sql,
		filepath.Join("..", "follow_up_args_gen.go"):     string(args),
	} {
		got, err := os.ReadFile(path) //nolint:gosec // fixed repo paths
		require.NoError(t, err)
		require.Equal(t, want, string(got), "%s is stale: run go generate ./internal/crm/adapters and commit the result", path)
	}
}
