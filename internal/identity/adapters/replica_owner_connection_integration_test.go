//go:build integration

// arch-test:no-timeout-needed — connects and returns; the statements it enables run on t.Context().

package adapters_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

// replicaOwner is a schema-owner connection whose session skips foreign keys and triggers
// (session_replication_role = replica, a startup parameter): the bulk seeds of a planner gate are
// statistics, not a graph. It closes with the test.
func replicaOwner(t *testing.T) *pgx.Conn {
	t.Helper()
	cfg, err := pgx.ParseConfig(sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	cfg.RuntimeParams["session_replication_role"] = "replica"
	conn, err := pgx.ConnectConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.WithoutCancel(t.Context())) })
	return conn
}
